// SPDX-License-Identifier: Apache-2.0

// Package hosted is the laptop side of the rysh.ai hosted runner (design 074,
// "Hosted runner"): start a run on the server with the workspace API key,
// keep a throwaway ssh key and the pinned host key for it, and hand the
// ssh_config to `##remote add`. The server side is rysh-server
// internal/hostedrunner; this package changes nothing there.
//
// Secrets: the workspace API key and the optional LLM key go in request
// headers or the request body only, never in an error, a log line, a file in
// the run directory or a command line.
package hosted

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
	"github.com/rysh-ai/rysh-cli-code/internal/limits"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// SSHUser is the unprivileged account inside every runner container.
const SSHUser = "rysh"

// SessionName and WorkDir are what the runner image creates (deploy/runner).
// WorkDir is relative to the SSH user's home (/home/rysh in the image): an ssh
// command starts there, so `cd work` lands in the same directory, and the
// binary carries no /home/<name>/ path for the release path guard to refuse.
const (
	SessionName = "work"
	WorkDir     = "work"
)

var (
	runIDRe   = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
	hostRe    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	hostKeyRe = regexp.MustCompile(`^ssh-ed25519 [A-Za-z0-9+/=]{20,200}( [^\r\n]*)?$`)
)

// Run is the server's run record (rysh-server hostedrunner.Run).
type Run struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Name        string `json:"name"`
	State       string `json:"state"`
	Source      string `json:"source,omitempty"`
	Host        string `json:"host,omitempty"`
	Port        int    `json:"port,omitempty"`
	HostKey     string `json:"host_key,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Size        string `json:"size,omitempty"` // small|default|large|xlarge; empty = the classic run
	// ForkOf is the run this one was forked from (##hosted fork).
	ForkOf    string    `json:"fork_of,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Conn is the server connection, normally read from the `upstream:` block of
// rysh.config.yaml.
type Conn struct {
	URL         string
	APIKey      string
	WorkspaceID string
}

// Validate refuses a connection that would send the key in clear text.
func (c Conn) Validate() error {
	if c.APIKey == "" {
		return errors.New("no workspace api key (set upstream.api_key in rysh.config.yaml, or run ##upstream connect <url> <api-key>)")
	}
	if c.WorkspaceID == "" {
		return errors.New("no workspace id (set upstream.workspace_id in rysh.config.yaml)")
	}
	return validateServerURL(c.URL)
}

// validateServerURL accepts https, or http to loopback only.
func validateServerURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("no server url (set upstream.url in rysh.config.yaml)")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := u.Hostname()
		if h == "localhost" {
			return nil
		}
		if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return errors.New("the server url must be https (the api key would travel in clear text)")
}

// StartOptions are what a user may choose; the server fixes everything else.
type StartOptions struct {
	Name        string
	Prompt      string
	LLMProvider string // anthropic | gemini | openai
	LLMModel    string
	LLMKey      string // sent in the request body only
	// FromSnapshot starts the run from a named snapshot (##hosted up --from).
	FromSnapshot string
}

// Client talks to the hosted-runs routes.
type Client struct {
	Conn
	HTTP *http.Client
	// Retry waits out a full sandbox host (503 + Retry-After); the zero value is the default.
	Retry Retry503
}

// Retry503 is how a call waits out rysh-server's "no host has room" answer (BG go-live S4):
// 503 with Retry-After in seconds, sent before anything was started. Each wait is what the
// server asks, at least 1 s and at most MaxWait; after Max retries the 503 is the answer. A 503
// without Retry-After (or with an HTTP date) is not retried.
type Retry503 struct {
	Max     int                                        // retries after the first try; 0 = 3, < 0 = none
	MaxWait time.Duration                              // cap on one wait; 0 = 60 s
	Sleep   func(context.Context, time.Duration) error // nil = a timer that ends with ctx
	Notify  func(attempt, max int, wait time.Duration) // called before each wait
}

func (r Retry503) limit() int {
	switch {
	case r.Max < 0:
		return 0
	case r.Max == 0:
		return 3
	}
	return r.Max
}

func (r Retry503) capWait(d time.Duration) time.Duration {
	limit := r.MaxWait
	if limit <= 0 {
		limit = 60 * time.Second
	}
	return min(max(d, time.Second), limit)
}

func (r Retry503) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// retryAfterSeconds reads a Retry-After in delta-seconds; an HTTP date or junk is not one.
func retryAfterSeconds(h string) (time.Duration, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(h))
	if err != nil || n < 0 {
		return 0, false
	}
	return time.Duration(n) * time.Second, true
}

// send does one call, building a fresh request for each try, and waits out a full host.
func (c *Client) send(ctx context.Context, newReq func() (*http.Request, error)) (*http.Response, error) {
	limit := c.Retry.limit()
	for attempt := 1; ; attempt++ {
		req, err := newReq()
		if err != nil {
			return nil, err
		}
		resp, err := c.httpFor(ctx).Do(req)
		if err != nil || resp.StatusCode != http.StatusServiceUnavailable || attempt > limit {
			return resp, err
		}
		ra, ok := retryAfterSeconds(resp.Header.Get("Retry-After"))
		if !ok {
			return resp, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		wait := c.Retry.capWait(ra)
		if c.Retry.Notify != nil {
			c.Retry.Notify(attempt, limit, wait)
		}
		if err := c.Retry.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: defaultCallTimeout}
}

// defaultCallTimeout bounds one call; a call that needs longer says so in its
// context (withCallTimeout).
const defaultCallTimeout = 90 * time.Second

type callTimeoutKey struct{}

// withCallTimeout gives the calls made with ctx their own bound (a sandbox
// create waits for the server's whole boot bound).
func withCallTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, callTimeoutKey{}, d)
}

// httpFor is the client for a call made with ctx.
func (c *Client) httpFor(ctx context.Context) *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	if d, ok := ctx.Value(callTimeoutKey{}).(time.Duration); ok && d > 0 {
		return &http.Client{Timeout: d}
	}
	return c.http()
}

// reachError is a call that never got an answer; Timeout tells a client
// timeout apart (its message is already scrubbed).
type reachError struct {
	msg     string
	timeout bool
	dropped bool // the connection closed with no answer (a restarted backend)
}

// droppedMidRequest is a connection the server closed before it answered.
func droppedMidRequest(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	s := err.Error()
	return strings.HasSuffix(s, ": EOF") || strings.Contains(s, "connection reset by peer")
}

// isDropped is a call whose connection closed with no answer.
func isDropped(err error) bool {
	var re *reachError
	return errors.As(err, &re) && re.dropped
}

func (e *reachError) Error() string { return e.msg }

// isTimeout is a call that timed out on the client side.
func isTimeout(err error) bool {
	var re *reachError
	return errors.As(err, &re) && re.timeout
}

// APIError is a failed call, with a message that is safe to show.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string { return e.Msg }

// refused answers a non-2xx reply: a design-098 402 as its one line
// (limits.RefusalLine, built from the body's fields, never its text), else
// friendly's sentence for the status.
func (c *Client) refused(status int, raw []byte, secrets []string) *APIError {
	if status == http.StatusPaymentRequired {
		if line, ok := limits.RefusalLine(c.URL, raw); ok {
			return &APIError{status, scrub(line, append(secrets, c.APIKey))}
		}
	}
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(raw, &e)
	// boat-api: a sandbox's first-boot install of the agent, and an agent that
	// exits at start, by their code.
	switch {
	case status == http.StatusServiceUnavailable && e.Code == "agent_installing":
		return &APIError{status, "the agent is still being installed in the sandbox (its first-boot install did not finish in time)"}
	case status == http.StatusConflict && e.Code == "agent_install_failed":
		return &APIError{status, "the agent could not be installed in the sandbox (its first-boot install failed)"}
	case status == http.StatusBadGateway && e.Code == "agent_exited":
		// boat-api AX-1: the agent exited at once or did not come up in 30 s.
		return &APIError{status, "the agent exited in the sandbox right after it started (it could not reach its service, or failed at start); nothing was handed over"}
	case status == http.StatusConflict && e.Code == "agent_not_ready":
		// A4-3d, A4-3e: a prompt or steer refused before Enter; safe to send again.
		return &APIError{status, "the agent cannot take a prompt or message now (it is waiting for a person's answer or its screen could not be read; for a prompt also when it is starting or busy, or the sandbox's image is too old); nothing was submitted, so you can send it again later; if it keeps coming, check the pane id or try a new sandbox"}
	case status == http.StatusBadGateway && e.Code == "prompt_unanswered":
		// A4-3d: typed, but no turn was seen. Never sent again by itself.
		return &APIError{status, "the agent was not seen to start on the prompt; it may still run, so check the pane before you send it again"}
	}
	return friendly(status, scrub(e.Error, append(secrets, c.APIKey)))
}

func friendly(status int, serverMsg string) *APIError {
	switch status {
	case http.StatusUnauthorized:
		return &APIError{status, "the server refused the api key (expired or revoked; check upstream.api_key)"}
	case http.StatusForbidden:
		return &APIError{status, "this api key is read-only; the hosted runner needs a key with write permission"}
	case http.StatusNotFound:
		return &APIError{status, "the hosted runner is not enabled for this workspace (or that run does not exist)"}
	case http.StatusTooManyRequests:
		return &APIError{status, "run quota reached; stop a run first (##hosted list, ##hosted stop <id>)"}
	case http.StatusServiceUnavailable:
		// rysh-server's "no host has room" answer (BG go-live S4): its own sentence, so the
		// wording has one source. Any other 503 stays generic.
		if strings.Contains(serverMsg, "limited preview") {
			return &APIError{status, clip(serverMsg, 200)}
		}

	case http.StatusBadRequest:
		// The server's 400 text names the field that is wrong; it never holds a
		// key. Drop it anyway if it echoes anything we sent.
		return &APIError{status, "the server refused the request: " + clip(serverMsg, 200)}
	}
	return &APIError{status, fmt.Sprintf("could not complete the request (HTTP %d)", status)}
}

// clip makes server text safe to print: every control character (C0, DEL, C1)
// becomes a space, and the result is at most n bytes, cut on a rune boundary.
func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func (c *Client) do(ctx context.Context, method, path string, body any, extra http.Header, out any, secrets ...string) error {
	if err := localonly.Check("sandboxes"); err != nil {
		return err
	}
	if err := c.Conn.Validate(); err != nil {
		return err
	}
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return err
		}
	}
	newReq := func() (*http.Request, error) {
		var rdr io.Reader
		if body != nil {
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.URL, "/")+path, rdr)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.APIKey) // the workspace routes read a rysh_ key from Authorization, not X-API-Key
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range extra {
			req.Header[k] = v
		}
		return req, nil
	}
	resp, err := c.send(ctx, newReq)
	if err != nil && droppedMidRequest(err) && (method == http.MethodGet || method == http.MethodDelete) && ctx.Err() == nil {
		// P3b: the backend restarted mid-request. A read or a delete is safe
		// to send again, once.
		resp, err = c.send(ctx, newReq)
	}
	if err != nil {
		var ne net.Error
		timeout := errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
		msg := "could not reach the server: " + scrub(err.Error(), append(secrets, c.APIKey))
		dropped := droppedMidRequest(err)
		if dropped && method != http.MethodGet && method != http.MethodDelete {
			// Never sent again: a second exec can run a command twice.
			msg = "the server restarted mid-request; the command may or may not have run (" + msg + ")"
		}
		return &reachError{msg: msg, timeout: timeout, dropped: dropped}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return c.refused(resp.StatusCode, raw, secrets)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("the server answered with something that is not a run record")
	}
	return nil
}

// scrub removes every secret that may have been echoed back.
func scrub(s string, secrets []string) string {
	for _, k := range secrets {
		if k != "" {
			s = strings.ReplaceAll(s, k, "[redacted]")
		}
	}
	return s
}

func idemKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (c *Client) runPath(id string) (string, error) {
	if !runIDRe.MatchString(id) {
		return "", fmt.Errorf("%q is not a run id", id)
	}
	return "/api/workspaces/" + url.PathEscape(c.WorkspaceID) + "/hosted-runs/" + id, nil
}

// Start asks the server for a new run that accepts publicKey.
func (c *Client) Start(ctx context.Context, o StartOptions, publicKey string) (Run, error) {
	body := map[string]any{"ssh_public_key": publicKey, "name": o.Name, "prompt": o.Prompt}
	if o.FromSnapshot != "" {
		body["from_snapshot"] = o.FromSnapshot
	}
	if o.LLMProvider != "" || o.LLMModel != "" || o.LLMKey != "" {
		body["llm_provider"] = o.LLMProvider
		body["llm_model"] = o.LLMModel
		body["llm_api_key"] = o.LLMKey
	}
	var run Run
	err := c.do(ctx, http.MethodPost, "/api/workspaces/"+url.PathEscape(c.WorkspaceID)+"/hosted-runs", body,
		http.Header{"Idempotency-Key": {idemKey()}}, &run, o.LLMKey)
	return run, err
}

// List returns the workspace's runs.
func (c *Client) List(ctx context.Context) ([]Run, error) {
	var out struct {
		Runs []Run `json:"runs"`
	}
	err := c.do(ctx, http.MethodGet, "/api/workspaces/"+url.PathEscape(c.WorkspaceID)+"/hosted-runs", nil, nil, &out)
	return out.Runs, err
}

// Get returns one run.
func (c *Client) Get(ctx context.Context, id string) (Run, error) {
	p, err := c.runPath(id)
	if err != nil {
		return Run{}, err
	}
	var run Run
	err = c.do(ctx, http.MethodGet, p, nil, nil, &run)
	return run, err
}

// Stop ends a run.
func (c *Client) Stop(ctx context.Context, id string) (Run, error) {
	p, err := c.runPath(id)
	if err != nil {
		return Run{}, err
	}
	var run Run
	err = c.do(ctx, http.MethodDelete, p, nil, nil, &run)
	return run, err
}

// KeyPair is a throwaway ed25519 key for one run.
type KeyPair struct {
	Private []byte // OpenSSH PEM
	Public  string // one authorized_keys line
}

// NewKeyPair makes a fresh key. The private half never leaves this machine.
func NewKeyPair() (KeyPair, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return KeyPair{}, err
	}
	block, err := ssh.MarshalPrivateKey(priv, "rysh-hosted")
	if err != nil {
		return KeyPair{}, err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return KeyPair{}, err
	}
	return KeyPair{
		Private: pem.EncodeToMemory(block),
		Public:  strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))),
	}, nil
}

// Alias is the ssh host alias `##remote add` uses for a run.
func Alias(id string) string { return "hosted-" + id }

// Paths are the files kept for one run.
type Paths struct {
	Dir        string
	Key        string
	KnownHosts string
	SSHConfig  string
	Meta       string
}

// Store keeps one private directory per run.
type Store struct{ Dir string }

func (s Store) paths(id string) (Paths, error) {
	if !runIDRe.MatchString(id) {
		return Paths{}, fmt.Errorf("%q is not a run id", id)
	}
	if s.Dir == "" {
		return Paths{}, errors.New("no state directory")
	}
	abs, err := filepath.Abs(s.Dir)
	if err != nil {
		return Paths{}, err
	}
	d := filepath.Join(abs, id)
	return Paths{Dir: d, Key: filepath.Join(d, "key"), KnownHosts: filepath.Join(d, "known_hosts"),
		SSHConfig: filepath.Join(d, "ssh_config"), Meta: filepath.Join(d, "run.json")}, nil
}

func checkRun(r Run) error {
	switch {
	case !runIDRe.MatchString(r.ID):
		return fmt.Errorf("the server sent an unusable run id")
	case !hostRe.MatchString(r.Host):
		return fmt.Errorf("the server sent an unusable host name")
	case r.Port < 1 || r.Port > 65535:
		return fmt.Errorf("the server sent an unusable port")
	case !hostKeyRe.MatchString(r.HostKey):
		return fmt.Errorf("the server sent no usable host key; refusing to connect without pinning one")
	}
	return nil
}

// Save writes the private key, the pinned host key, an ssh_config for
// `##remote add --ssh-config`, and a run.json without any secret.
func (s Store) Save(r Run, kp KeyPair) (Paths, error) { return s.SaveAs(r, kp, SSHUser) }

// sshUserRe is a login name ssh can never read as an option.
var sshUserRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// SaveAs is Save with the sandbox's login user (rysh Sandboxes VMs log in as
// "user"; the container runner as rysh).
func (s Store) SaveAs(r Run, kp KeyPair, user string) (Paths, error) {
	if !sshUserRe.MatchString(user) {
		return Paths{}, fmt.Errorf("%q is not a login name", user)
	}
	if err := checkRun(r); err != nil {
		return Paths{}, err
	}
	p, err := s.paths(r.ID)
	if err != nil {
		return Paths{}, err
	}
	if err := os.MkdirAll(filepath.Dir(p.Dir), 0o700); err != nil {
		return Paths{}, err
	}
	if err := os.Mkdir(p.Dir, 0o700); err != nil && !os.IsExist(err) {
		return Paths{}, err
	}
	if err := os.Chmod(p.Dir, 0o700); err != nil {
		return Paths{}, err
	}
	fields := strings.Fields(r.HostKey)
	known := fmt.Sprintf("[%s]:%d %s %s\n", r.Host, r.Port, fields[0], fields[1])
	cfg := fmt.Sprintf("Host %s\n    HostName %s\n    Port %d\n    User %s\n    IdentityFile %s\n    IdentitiesOnly yes\n    UserKnownHostsFile %s\n    StrictHostKeyChecking yes\n",
		Alias(r.ID), r.Host, r.Port, user, p.Key, p.KnownHosts)
	meta, _ := json.MarshalIndent(r, "", "  ")
	for _, f := range []struct {
		path string
		data []byte
	}{{p.Key, kp.Private}, {p.KnownHosts, []byte(known)}, {p.SSHConfig, []byte(cfg)}, {p.Meta, append(meta, '\n')}} {
		if err := writePrivate(f.path, f.data); err != nil {
			return Paths{}, err
		}
	}
	return p, nil
}

func writePrivate(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// Load reads a saved run.
func (s Store) Load(id string) (Run, Paths, error) {
	p, err := s.paths(id)
	if err != nil {
		return Run{}, Paths{}, err
	}
	b, err := os.ReadFile(p.Meta)
	if err != nil {
		return Run{}, Paths{}, fmt.Errorf("no saved run %s on this machine", id)
	}
	var r Run
	if err := json.Unmarshal(b, &r); err != nil {
		return Run{}, Paths{}, err
	}
	return r, p, nil
}

// List returns every saved run.
func (s Store) List() ([]Run, error) {
	ents, err := os.ReadDir(s.Dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Run
	for _, e := range ents {
		if !e.IsDir() || !runIDRe.MatchString(e.Name()) {
			continue
		}
		if r, _, err := s.Load(e.Name()); err == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// Remove deletes a run's directory, including the private key.
func (s Store) Remove(id string) error {
	p, err := s.paths(id)
	if err != nil {
		return err
	}
	return os.RemoveAll(p.Dir)
}

// Fork asks the server for n forks of run id, each accepting publicKey. The
// forks start from the run's current home; the model key is sent fresh (a
// fork never inherits the parent's) and in the body only.
func (c *Client) Fork(ctx context.Context, id string, n int, o StartOptions, publicKey string) ([]Run, error) {
	p, err := c.runPath(id)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"count": n, "ssh_public_key": publicKey}
	if o.LLMProvider != "" || o.LLMModel != "" || o.LLMKey != "" {
		body["llm_provider"] = o.LLMProvider
		body["llm_model"] = o.LLMModel
		body["llm_api_key"] = o.LLMKey
	}
	var out struct {
		Runs []Run `json:"runs"`
	}
	err = c.do(ctx, http.MethodPost, p+"/fork", body, http.Header{"Idempotency-Key": {idemKey()}}, &out, o.LLMKey)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil, &APIError{ae.Status, "fork is not enabled on this server, or that run does not exist or was not started by you"}
	}
	return out.Runs, err
}
