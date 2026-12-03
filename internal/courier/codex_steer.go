// SPDX-License-Identifier: Apache-2.0

package courier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// Codex mid-turn input (N3-CX; out/n3/N3-CX-codex-steer-design.md, root
// a88a0fedd). A ##codex --steerable pane runs its TUI on an app-server rysh
// started (`rysh codex-host`, agentenv/codex_host.go) on a unix socket in the
// daemon's 0700 directory. The app-server's documented turn/steer "appends
// user input to the active in-flight turn"; expectedTurnId "must match the
// active turn id", so a turn that ends between the look and the steer is
// refused, never steered into the next one. With no turn in progress, or on
// any failure, the message goes the old way: `codex queue` (next turn).
// Nothing is ever typed into the pane.
//
// The protocol is checked against learn.chatgpt.com/docs/app-server only, not
// a real binary: open questions OQ-1..OQ-4 in the design.
const (
	// MetaCodexAppServer is the unix socket of the codex app-server rysh
	// started for a ##codex --steerable pane. Only the daemon stamps it, and
	// the courier uses it only while CodexAppServer names the same socket.
	MetaCodexAppServer = "codex.app_server"
	// RouteCodexSteer delivers into a running codex turn.
	RouteCodexSteer = "codex-steer"
)

// codexSteerTimeout bounds one steer, dial to answer.
var codexSteerTimeout = 5 * time.Second

// CodexAppServer is the socket of the app-server the daemon adopted for a
// pane in this run, or "" (no ##codex --steerable, a restart, a closed pane):
// then a stamp alone routes nothing to it. The actors package sets it.
var CodexAppServer = func(paneID string) string { return "" }

// planCodexSteer is the route for a codex pane whose stamped socket is the one
// the daemon adopted, or ok=false (the caller falls through to codex queue).
func planCodexSteer(t Target, meta map[string]string) (Route, bool) {
	sock, thread := strings.TrimSpace(meta[MetaCodexAppServer]), strings.TrimSpace(meta[MetaCodexSession])
	if sock == "" || thread == "" || !isCodex(t) || CodexAppServer(t.PaneID) != sock {
		return Route{}, false
	}
	return Route{RouteCodexSteer, sock + "|" + thread}, true
}

// dispatchCodexSteer steers the running turn, else queues for the next one.
func dispatchCodexSteer(ctx context.Context, r Route, text string) error {
	sock, thread, _ := strings.Cut(r.Address, "|")
	if steered, _ := SendCodexSteer(ctx, sock, thread, text); steered {
		return nil
	}
	bin, err := CodexBin()
	if err != nil {
		return fmt.Errorf("codex not found: %v", err)
	}
	return SendCodexQueue(ctx, bin, thread, text)
}

type codexRPC struct {
	ID     *int            `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params any             `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// SendCodexSteer steers text into the thread's turn in progress. It reports
// steered=false with no error when no turn is in progress, and with the
// reason on any failure; the text is one JSON string field, never argv or log.
func SendCodexSteer(ctx context.Context, socket, thread, text string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, codexSteerTimeout)
	defer cancel()
	d := websocket.Dialer{
		NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var nd net.Dialer
			return nd.DialContext(ctx, "unix", socket)
		},
		HandshakeTimeout: codexSteerTimeout,
	}
	// No Origin header: the app-server refuses a request that has one.
	c, resp, err := d.DialContext(ctx, "ws://localhost/", http.Header{})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return false, fmt.Errorf("codex app-server: %w", err)
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetReadDeadline(dl)
		_ = c.SetWriteDeadline(dl)
	}
	go func() { <-ctx.Done(); _ = c.Close() }()

	id := 0
	call := func(method string, params any) (json.RawMessage, error) {
		id++
		want := id
		if err := c.WriteJSON(codexRPC{ID: &want, Method: method, Params: params}); err != nil {
			return nil, err
		}
		for {
			var m codexRPC
			if err := c.ReadJSON(&m); err != nil {
				return nil, err
			}
			if m.ID == nil || *m.ID != want || m.Method != "" {
				continue // a notification, or a request from the server
			}
			if m.Error != nil {
				return nil, fmt.Errorf("%s: %s", method, m.Error.Message)
			}
			return m.Result, nil
		}
	}
	if _, err := call("initialize", map[string]any{"clientInfo": map[string]string{"name": "rysh", "title": "rysh", "version": "1"}}); err != nil {
		return false, fmt.Errorf("codex app-server: %w", err)
	}
	if err := c.WriteJSON(codexRPC{Method: "initialized", Params: map[string]any{}}); err != nil {
		return false, fmt.Errorf("codex app-server: %w", err)
	}
	raw, err := call("thread/turns/list", map[string]any{"threadId": thread, "limit": 1, "itemsView": "notLoaded"})
	if err != nil {
		return false, fmt.Errorf("codex app-server: %w", err)
	}
	var turns struct {
		Data []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &turns) != nil {
		return false, errors.New("codex app-server: unreadable thread/turns/list answer")
	}
	if len(turns.Data) == 0 || turns.Data[0].Status != "inProgress" || turns.Data[0].ID == "" {
		return false, nil
	}
	turn := turns.Data[0].ID
	raw, err = call("turn/steer", map[string]any{
		"threadId":       thread,
		"input":          []map[string]string{{"type": "text", "text": text}},
		"expectedTurnId": turn,
	})
	if err != nil {
		return false, fmt.Errorf("codex app-server: %w", err)
	}
	var got struct {
		TurnID string `json:"turnId"`
	}
	if json.Unmarshal(raw, &got) != nil || got.TurnID != turn {
		return false, errors.New("codex app-server: turn/steer did not accept the turn in progress")
	}
	return true, nil
}
