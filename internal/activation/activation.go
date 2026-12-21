// SPDX-License-Identifier: Apache-2.0

// Package activation reports a signed-in user's first agent pane to their rysh
// server, once (A1, the M1 scorecard's "first agent pane" step). The report is
// one fixed word: {"event":"agent_pane"} — no pane id, name, cwd, prompt or
// session. Contract: out/a1-cli-contract.md (session-persist; agreed with
// founder-tools, who owns the server half, and reviewed by cli-core).
package activation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// Event is the first-agent-pane word; the template words (template.go) are the
// only others the client reports. The server records the rest.
const Event = "agent_pane"

// OptOutEnv turns the report off when set to 1.
const OptOutEnv = "RYSH_NO_ACTIVATION"

// Conn is where to report: the session's rysh server and key.
type Conn struct{ URL, Key string }

// Outcome is what a report did.
type Outcome int

const (
	Recorded    Outcome = iota // 204: the marker is written
	Already                    // the marker says it was reported: nothing sent
	NotSignedIn                // no server or no key, or 401: nothing recorded
	Retry                      // 429, 5xx, network, timeout: try at the next start
	Refused                    // 400, 403, 404: the server does not take it here
	OptedOut                   // RYSH_NO_ACTIVATION=1: nothing sent
	BadURL                     // not https (or http to loopback): the key is never sent there
)

func (o Outcome) String() string {
	return [...]string{"recorded", "already", "not-signed-in", "retry", "refused", "opted-out", "bad-url"}[o]
}

// Reporter sends the report. StatePath is the marker file
// (DefaultStatePath in the daemon).
type Reporter struct {
	StatePath string
	HTTP      *http.Client
	UserAgent string
	Now       func() time.Time
	Env       func(string) string
}

// DefaultStatePath is ~/.rysh/state/activation.json.
func DefaultStatePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".rysh", "state", "activation.json"), nil
}

// state is the marker: server origin -> event -> first recorded (UTC).
type state map[string]map[string]string

// ReportAgentPane reports the first agent pane for c, unless the marker says
// it was, the user opted out, or the session is not signed in. Only a 204
// writes the marker; anything else leaves the next start to try again.
func (r *Reporter) ReportAgentPane(ctx context.Context, c Conn) (Outcome, error) {
	return r.report(ctx, c, Event)
}

// report sends one fixed event word once per server origin (the marker).
func (r *Reporter) report(ctx context.Context, c Conn, event string) (Outcome, error) {
	env := r.Env
	if env == nil {
		env = os.Getenv
	}
	if strings.TrimSpace(env(OptOutEnv)) == "1" {
		return OptedOut, nil
	}
	if localonly.Check("activation") != nil {
		return OptedOut, nil // local-only mode: nothing sent, no marker
	}
	base, key := strings.TrimRight(strings.TrimSpace(c.URL), "/"), strings.TrimSpace(c.Key)
	if base == "" || key == "" {
		return NotSignedIn, nil
	}
	origin, err := Origin(base)
	if err != nil {
		return BadURL, err
	}
	if !keySafe(origin) {
		return BadURL, fmt.Errorf("activation: %s is not https (or http to loopback); the key is not sent there", origin)
	}
	st := r.load()
	if st[origin][event] != "" {
		return Already, nil
	}

	body, _ := json.Marshal(map[string]string{"event": event})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/me/activation", bytes.NewReader(body))
	if err != nil {
		return BadURL, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	if r.UserAgent != "" {
		req.Header.Set("User-Agent", r.UserAgent)
	}
	hc := r.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	// Never follow a redirect: the key would go with it.
	cl := *hc
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cl.Do(req)
	if err != nil {
		return Retry, fmt.Errorf("activation: %w", err)
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK:
		now := time.Now
		if r.Now != nil {
			now = r.Now
		}
		if st[origin] == nil {
			st[origin] = map[string]string{}
		}
		st[origin][event] = now().UTC().Format(time.RFC3339)
		if err := r.save(st); err != nil {
			// Reported, but not remembered: a later start reports again, which
			// the server answers 204 (idempotent).
			return Recorded, fmt.Errorf("activation: reported, but the marker was not written: %w", err)
		}
		return Recorded, nil
	case resp.StatusCode == http.StatusUnauthorized:
		return NotSignedIn, nil
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound:
		return Refused, fmt.Errorf("activation: the server answered %d", resp.StatusCode)
	default:
		return Retry, fmt.Errorf("activation: the server answered %d", resp.StatusCode)
	}
}

// Origin is a server URL's scheme://host[:port].
func Origin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("activation: not a server url")
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), nil
}

// keySafe: https, or http to a loopback host only.
func keySafe(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		ip := net.ParseIP(h)
		return h == "localhost" || (ip != nil && ip.IsLoopback())
	}
	return false
}

func (r *Reporter) load() state {
	st := state{}
	if b, err := os.ReadFile(r.StatePath); err == nil {
		_ = json.Unmarshal(b, &st) // unreadable = no marker: the server is idempotent
	}
	return st
}

// save writes the marker atomically, 0600 in a 0700 directory.
func (r *Reporter) save(st state) error {
	if err := privfile.MkdirAllOwnerOnly(filepath.Dir(r.StatePath)); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return privfile.WriteFile(r.StatePath, append(b, '\n'))
}
