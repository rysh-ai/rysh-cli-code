// SPDX-License-Identifier: Apache-2.0

package courier

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// OpenCode's documented mid-turn input (N3-CX; out/n3/N3-CX-design.md):
// POST <server>/api/session/<id>/prompt {"text":…,"delivery":"steer"}
// (opencode.ai/docs/openapi.json, Session.Inbox.Delivery steer|queue).
//
// A ##opencode launch stamps both meta keys once exec-clean has started the
// pane's private server and the daemon adopted its handoff (actors/
// opencode_server.go); a pane without them (the user's own --server, a
// restore) has no route and gets messages on its next turn.
const (
	// MetaOpenCodeServer is the loopback URL of the opencode server rysh
	// launched for the pane; MetaOpenCodeSession its session id.
	MetaOpenCodeServer  = "opencode.server"
	MetaOpenCodeSession = "opencode.session_id"
)

// RouteOpenCodeSteer delivers into a running opencode turn.
const RouteOpenCodeSteer = "opencode-steer"

// openCodeTimeout bounds one steer, dial to answer.
const openCodeTimeout = 5 * time.Second

// OpenCodePassword is the per-pane server password the launch generated, held
// in the daemon's memory only, or "" when no rysh-owned server is live for the
// pane: then nothing is sent (a stale stamp after a restart, or a port another
// process took, never gets the message). Never logged, never argv.
var OpenCodePassword = func(paneID string) string { return "" }

var openCodeSessionRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// openCodeLoopback accepts only http://127.0.0.1:port or http://[::1]:port:
// no name (no DNS), no userinfo, no path tricks.
func openCodeLoopback(server string) (*url.URL, error) {
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Port() == "" {
		return nil, errors.New("opencode server must be a loopback http://127.0.0.1:<port> URL")
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return nil, errors.New("opencode server must be a loopback http://127.0.0.1:<port> URL")
	}
	return &url.URL{Scheme: "http", Host: u.Host}, nil
}

// OpenCodeLoopback reports whether server is a loopback http URL the steer
// route accepts (the launch checks the URL its server printed with it).
func OpenCodeLoopback(server string) error {
	_, err := openCodeLoopback(server)
	return err
}

// SendOpenCodeSteer posts one steer into an opencode session. Success is the
// documented 200 whose receipt says it was taken as a steer.
func SendOpenCodeSteer(ctx context.Context, server, session, password, text string) error {
	base, err := openCodeLoopback(server)
	if err != nil {
		return err
	}
	if !openCodeSessionRE.MatchString(session) {
		return errors.New("not an opencode session id")
	}
	if password == "" {
		return errors.New("no live rysh-owned opencode server for this pane (run ##opencode again)")
	}
	body, err := json.Marshal(map[string]string{"text": text, "delivery": "steer"})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, openCodeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base.String()+"/api/session/"+session+"/prompt", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth("opencode", password)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("opencode steer: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("opencode steer: HTTP %d", resp.StatusCode)
	}
	var receipt struct {
		Data struct {
			Delivery string `json:"delivery"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &receipt) != nil || receipt.Data.Delivery != "steer" {
		return fmt.Errorf("opencode took it as %q, not a steer", receipt.Data.Delivery)
	}
	return nil
}

// planOpenCode is the route for an opencode pane with both stamps, or ok=false.
func planOpenCode(t Target, meta map[string]string) (Route, bool, error) {
	if !strings.Contains(strings.ToLower(t.Program), "opencode") {
		return Route{}, false, nil
	}
	server, session := strings.TrimSpace(meta[MetaOpenCodeServer]), strings.TrimSpace(meta[MetaOpenCodeSession])
	if server == "" || session == "" {
		return Route{}, false, nil
	}
	if _, err := openCodeLoopback(server); err != nil {
		return Route{}, false, fmt.Errorf("%w: %v", ErrPermanent, err)
	}
	return Route{RouteOpenCodeSteer, server + "|" + session}, true, nil
}
