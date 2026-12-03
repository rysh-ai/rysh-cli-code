// SPDX-License-Identifier: Apache-2.0

package main

// `rysh mcp serve --http` (T3-5): the design-067 tools for an outside agent
// on this machine over MCP Streamable HTTP, with no rysh.ai in the path.
//
//   - Loopback only. The listen address must be 127.0.0.1, ::1 or localhost;
//     anything else is refused before a socket is opened. Requests whose Host
//     is not loopback, or whose Origin (when sent) is not, get 403: a web page
//     the user opens cannot reach the server through DNS rebinding.
//   - A per-session bearer token, 32 random bytes, kept in
//     <session dir>/<session>/mcp-http.json (owner-only) next to the webhook
//     secret. It is reused across restarts (client configs keep working) and
//     replaced by --rotate-token. It is never printed: `rysh mcp headers`
//     hands it to a client's headers helper through a pipe and refuses a
//     terminal, so it does not land on a pane's screen.
//   - The tools, --allow-write, the daemon's policy gate and its audit are
//     exactly the stdio server's (one dispatcher, stdioMCPServer.answer).
//   - Events: GET /mcp is the MCP server-to-client SSE stream and carries
//     notifications/rysh/pane_state; GET /events is the same events as plain
//     SSE. --webhook <url> POSTs each event, signed (internal/mcpserve).

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/mcpserve"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
)

// mcpHTTPProtocolVersions are the versions the HTTP transport agrees, newest
// first (Streamable HTTP is 2025-03-26 and later; an older client is answered
// with the newest).
var mcpHTTPProtocolVersions = []string{"2025-06-18", "2025-03-26"}

const (
	mcpHTTPStateFile = "mcp-http.json"
	mcpHTTPMaxBody   = 8 << 20
	// mcpHTTPKeepAlive is how often an idle event stream gets a comment line,
	// so a client (or the server) notices a dead connection.
	mcpHTTPKeepAlive = 25 * time.Second
)

// mcpHTTPListenAddr checks addr is a loopback host:port and returns the
// address to bind ("localhost" binds 127.0.0.1, never a resolver's answer).
func mcpHTTPListenAddr(addr string) (string, error) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return "", fmt.Errorf("--listen %q: want host:port on this machine, e.g. 127.0.0.1:7739", addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return "", fmt.Errorf("--listen %q: bad port", addr)
	}
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	if host == "" || !mcpserve.IsLoopbackHost(host) {
		return "", fmt.Errorf("--listen %q: the MCP HTTP server binds only to this machine (127.0.0.1, ::1 or localhost)", addr)
	}
	return net.JoinHostPort(host, port), nil
}

// mcpHTTPState is the owner-only file beside the session's audit log.
type mcpHTTPState struct {
	URL           string `json:"url,omitempty"`
	Token         string `json:"token"`
	WebhookSecret string `json:"webhook_secret"`
}

// mcpHTTPTokenDirHidden says why the token file may not live under
// sessionDir, or nil. The token is out of a sandboxed agent's reach only
// because every sandbox hides the rysh dir (internal/sandbox stateDirs); a
// session dir moved elsewhere (session.dir, RYSH_SESSION_DIR) is not hidden,
// so --http refuses it (SD-1, security-lead ledger 1054). Symlinks are
// resolved as far as the paths exist, so a link inside the rysh dir that
// points out of it does not pass.
func mcpHTTPTokenDirHidden(sessionDir, ryshDir string) error {
	if strings.TrimSpace(sessionDir) == "" {
		return errors.New("no session directory to keep the MCP token in")
	}
	if strings.TrimSpace(ryshDir) == "" {
		return errors.New("the rysh directory is not known, so the MCP token cannot be kept where sandboxed agents cannot read it")
	}
	inside := func(p, base string) bool {
		rel, err := filepath.Rel(base, p)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	s, r := resolveExisting(sessionDir), resolveExisting(ryshDir)
	if !inside(filepath.Clean(sessionDir), filepath.Clean(ryshDir)) || !inside(s, r) {
		return fmt.Errorf("the session directory %s is outside the rysh directory %s; sandboxes hide only the rysh directory, so the MCP token would be readable by sandboxed agents. Keep sessions under the rysh directory (unset session.dir / RYSH_SESSION_DIR) to use --http", sessionDir, ryshDir)
	}
	return nil
}

// resolveExisting is p with symlinks resolved in its longest existing prefix.
func resolveExisting(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(p, rest)
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

func mcpHTTPStatePath(cfg config.Config, sess string) string {
	return filepath.Join(cfg.SessionDir, sess, mcpHTTPStateFile)
}

func randomHex32() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func validHex32(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32
}

// readMCPHTTPState reads the state file; a file another user could read is
// refused, not trusted.
func readMCPHTTPState(path string) (mcpHTTPState, error) {
	var st mcpHTTPState
	if err := privfile.Check(path); err != nil {
		return st, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("%s: %v", path, err)
	}
	if !validHex32(st.Token) || !validHex32(st.WebhookSecret) {
		return st, fmt.Errorf("%s: no valid token", path)
	}
	return st, nil
}

func writeMCPHTTPState(path string, st mcpHTTPState) error {
	if err := privfile.MkdirAll(filepath.Dir(path)); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return privfile.WriteFile(path, append(b, '\n'))
}

// loadMCPHTTPState returns the session's token and webhook secret, making
// new ones when there are none, the file is not usable, or rotate is set.
func loadMCPHTTPState(path string, rotate bool) (mcpHTTPState, error) {
	if !rotate {
		if st, err := readMCPHTTPState(path); err == nil {
			return st, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("mcp http: state file not usable; making a new token", "path", path, "error", err)
		}
	}
	var st mcpHTTPState
	var err error
	if st.Token, err = randomHex32(); err != nil {
		return st, err
	}
	if st.WebhookSecret, err = randomHex32(); err != nil {
		return st, err
	}
	return st, writeMCPHTTPState(path, st)
}

// --- the handler ----------------------------------------------------------------

// mcpHTTPHandler serves /mcp and /events for srv. Every request must carry
// the bearer token and come from this machine.
func mcpHTTPHandler(srv stdioMCPServer, token string, hub *mcpserve.Hub) http.Handler {
	want := []byte("Bearer " + token)
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			mcpHTTPPost(w, r, srv)
		case http.MethodGet:
			mcpHTTPStream(w, r, hub, true)
		case http.MethodDelete:
			w.WriteHeader(http.StatusOK) // no server-side session to end
		default:
			w.Header().Set("Allow", "GET, POST, DELETE")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		mcpHTTPStream(w, r, hub, false)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHostHeader(r.Host) || !loopbackOrigin(r.Header.Get("Origin")) {
			http.Error(w, "forbidden: this server answers only this machine", http.StatusForbidden)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="rysh"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func loopbackHostHeader(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return host != "" && mcpserve.IsLoopbackHost(host)
}

func loopbackOrigin(origin string) bool {
	if origin == "" {
		return true // not a browser
	}
	u, err := url.Parse(origin)
	return err == nil && u.Hostname() != "" && mcpserve.IsLoopbackHost(u.Hostname())
}

// mcpHTTPPost answers one JSON-RPC message. A notification or a response
// from the client is accepted with 202 and no body.
func mcpHTTPPost(w http.ResponseWriter, r *http.Request, srv stdioMCPServer) {
	body, err := io.ReadAll(io.LimitReader(r.Body, mcpHTTPMaxBody+1))
	if err != nil {
		http.Error(w, "could not read the request", http.StatusBadRequest)
		return
	}
	if len(body) > mcpHTTPMaxBody {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	writeJSON := func(resp companyRPCResponse) {
		resp.JSONRPC = "2.0"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}
	body = bytes.TrimSpace(body)
	if len(body) > 0 && body[0] == '[' {
		writeJSON(companyRPCResponse{ID: json.RawMessage("null"), Error: &companyRPCError{Code: -32600, Message: "batches are not supported; send one message per request"}})
		return
	}
	var req companyRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(companyRPCResponse{ID: json.RawMessage("null"), Error: &companyRPCError{Code: -32700, Message: "parse error: " + err.Error()}})
		return
	}
	if req.isNotification() || req.Method == "" {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(srv.answer(req))
}

// mcpHTTPStream writes pane events as server-sent events until the client
// goes away. asMCP wraps each one as a JSON-RPC notification.
func mcpHTTPStream(w http.ResponseWriter, r *http.Request, hub *mcpserve.Hub, asMCP bool) {
	fl, ok := w.(http.Flusher)
	if !ok || hub == nil {
		http.Error(w, "event stream not available", http.StatusMethodNotAllowed)
		return
	}
	evs, stop := hub.Subscribe()
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	fl.Flush()
	keep := time.NewTicker(mcpHTTPKeepAlive)
	defer keep.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keep.C:
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return
			}
			fl.Flush()
		case ev := <-evs:
			var v any = ev
			if asMCP {
				v = map[string]any{"jsonrpc": "2.0", "method": "notifications/rysh/pane_state", "params": ev}
			}
			b, err := json.Marshal(v)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", mcpHTTPEventName(asMCP), b); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

func mcpHTTPEventName(asMCP bool) string {
	if asMCP {
		return "message"
	}
	return "pane"
}

// --- serving -------------------------------------------------------------------

// serveMCPHTTP runs the HTTP server for srv until SIGINT/SIGTERM.
func serveMCPHTTP(cfg config.Config, sess, listen string, rotate bool, webhooks []string, srv stdioMCPServer, tools *mcpserve.Tools) error {
	addr, err := mcpHTTPListenAddr(listen)
	if err != nil {
		return err
	}
	for _, u := range webhooks {
		if err := mcpserve.ValidateWebhookURL(u); err != nil {
			return err
		}
	}
	if err := mcpHTTPTokenDirHidden(cfg.SessionDir, cfg.RyshDir); err != nil {
		return err
	}
	path := mcpHTTPStatePath(cfg, sess)
	st, err := loadMCPHTTPState(path, rotate)
	if err != nil {
		return fmt.Errorf("mcp http token: %w", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	st.URL = "http://" + ln.Addr().String() + "/mcp"
	if err := writeMCPHTTPState(path, st); err != nil {
		return fmt.Errorf("mcp http state: %w", err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	hub := mcpserve.NewHub(tools, time.Second)
	go hub.Run(ctx)
	secret, _ := hex.DecodeString(st.WebhookSecret)
	for _, u := range webhooks {
		evs, stop := hub.Subscribe()
		defer stop()
		wh := &mcpserve.Webhook{URL: u, Secret: secret}
		go wh.Forward(ctx, evs, func(err error) { slog.Warn("mcp webhook delivery failed", "error", err) })
	}

	hs := &http.Server{Handler: mcpHTTPHandler(srv, st.Token, hub), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = hs.Shutdown(sctx)
	}()
	fmt.Fprintf(os.Stderr, "%s mcp: serving session %q on %s (token: %s headers --session %s)\n",
		progname.Name(), sess, st.URL, progname.Name(), sess)
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// writeMCPHeaders prints the client headers as JSON (Claude Code's
// headersHelper format). It refuses a terminal: the token goes into a pipe,
// never onto a screen.
func writeMCPHeaders(w io.Writer, isTerminal bool, token string) error {
	if isTerminal {
		return fmt.Errorf("refusing to print the MCP token to a terminal; use `%s mcp headers` as a client's headers helper (it reads a pipe)", progname.Name())
	}
	return json.NewEncoder(w).Encode(map[string]string{"Authorization": "Bearer " + token})
}

// runMCPHeaders implements `rysh mcp headers [--session <name>]`.
func runMCPHeaders(cfg config.Config, rest []string) error {
	rest, sess := extractStringFlag(rest, "--session")
	if len(rest) != 0 {
		return errors.New(progname.Rewrite("usage: rysh mcp headers [--session <name>]"))
	}
	if sess == "" {
		sess = cfg.SessionName
	}
	st, err := readMCPHTTPState(mcpHTTPStatePath(cfg, sess))
	if err != nil {
		return fmt.Errorf("no MCP HTTP token for session %q (start `%s mcp serve --http` first): %w", sess, progname.Name(), err)
	}
	return writeMCPHeaders(os.Stdout, term.IsTerminal(int(os.Stdout.Fd())), st.Token)
}
