// SPDX-License-Identifier: Apache-2.0

package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAgent is an ACP agent in the test process: it reads the client's lines
// from one pipe and writes its own to another. No subprocess, no PATH.
type fakeAgent struct {
	t    *testing.T
	in   *bufio.Scanner // what the client wrote
	out  io.Writer      // what the client reads
	mu   sync.Mutex
	seen []map[string]any
}

type harness struct {
	agent *fakeAgent
	user  chan string
	intr  chan struct{}
	out   *syncBuf
	done  chan error
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func start(t *testing.T) *harness {
	t.Helper()
	cr, cw := io.Pipe() // client -> agent
	ar, aw := io.Pipe() // agent -> client
	h := &harness{
		agent: &fakeAgent{t: t, in: bufio.NewScanner(cr), out: aw},
		user:  make(chan string),
		intr:  make(chan struct{}, 1),
		out:   &syncBuf{},
		done:  make(chan error, 1),
	}
	h.agent.in.Buffer(make([]byte, 1<<20), 1<<20)
	go func() {
		h.done <- Run(context.Background(), Config{
			AgentIn: cw, AgentOut: ar, User: h.user, Interrupt: h.intr,
			Out: h.out, Cwd: "/work", ClientVersion: "test",
		})
		aw.Close()
	}()
	t.Cleanup(func() { cr.Close(); aw.Close() })
	return h
}

// next reads the client's next message.
func (a *fakeAgent) next() map[string]any {
	a.t.Helper()
	ch := make(chan map[string]any, 1)
	go func() {
		if !a.in.Scan() {
			ch <- nil
			return
		}
		var m map[string]any
		if err := json.Unmarshal(a.in.Bytes(), &m); err != nil {
			a.t.Errorf("client wrote a line that is not JSON: %q", a.in.Text())
		}
		ch <- m
	}()
	select {
	case m := <-ch:
		if m != nil {
			a.mu.Lock()
			a.seen = append(a.seen, m)
			a.mu.Unlock()
		}
		return m
	case <-time.After(5 * time.Second):
		a.t.Fatal("timed out waiting for the client")
		return nil
	}
}

func (a *fakeAgent) expect(method string) map[string]any {
	a.t.Helper()
	m := a.next()
	if m == nil || m["method"] != method {
		a.t.Fatalf("want %s, got %v", method, m)
	}
	return m
}

func (a *fakeAgent) send(v any) {
	a.t.Helper()
	b, _ := json.Marshal(v)
	if bytes.Contains(b, []byte("\n")) {
		a.t.Fatal("fake agent line has a newline")
	}
	if _, err := a.out.Write(append(b, '\n')); err != nil {
		a.t.Fatalf("send: %v", err)
	}
}

func (a *fakeAgent) reply(req map[string]any, result any) {
	a.send(map[string]any{"jsonrpc": "2.0", "id": req["id"], "result": result})
}

func (a *fakeAgent) update(u map[string]any) {
	a.send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "s1", "update": u}})
}

// handshake answers initialize and session/new.
func (h *harness) handshake(t *testing.T) map[string]any {
	t.Helper()
	init := h.agent.expect("initialize")
	h.agent.reply(init, map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}, "authMethods": []any{}})
	nw := h.agent.expect("session/new")
	h.agent.reply(nw, map[string]any{"sessionId": "s1"})
	return init
}

func (h *harness) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-h.done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
		return nil
	}
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

func TestHandshakeAdvertisesNoFileOrTerminalAccess(t *testing.T) {
	h := start(t)
	init := h.handshake(t)
	p := init["params"].(map[string]any)
	if p["protocolVersion"] != float64(1) {
		t.Errorf("protocolVersion = %v", p["protocolVersion"])
	}
	caps, _ := p["clientCapabilities"].(map[string]any)
	fs, _ := caps["fs"].(map[string]any)
	if caps["terminal"] != false || fs["readTextFile"] != false || fs["writeTextFile"] != false {
		t.Errorf("clientCapabilities = %v: rysh grants the agent no file or terminal access through ACP", caps)
	}
	nw := h.agent.seen[1]["params"].(map[string]any)
	if nw["cwd"] != "/work" || nw["mcpServers"] == nil {
		t.Errorf("session/new params = %v", nw)
	}
	close(h.user)
	if err := h.wait(t); err != nil {
		t.Errorf("Run after EOF: %v", err)
	}
}

func TestPromptRendersTextToolCallsAndPlan(t *testing.T) {
	h := start(t)
	h.handshake(t)
	go func() { h.user <- "fix the bug" }()
	pr := h.agent.expect("session/prompt")
	params := pr["params"].(map[string]any)
	blocks := params["prompt"].([]any)
	if params["sessionId"] != "s1" || len(blocks) != 1 || blocks[0].(map[string]any)["text"] != "fix the bug" || blocks[0].(map[string]any)["type"] != "text" {
		t.Errorf("prompt params = %v", params)
	}
	h.agent.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Looking "}})
	h.agent.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "now."}})
	h.agent.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "c1", "title": "Read main.go", "kind": "read", "status": "pending"})
	h.agent.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c1", "status": "completed"})
	h.agent.update(map[string]any{"sessionUpdate": "plan", "entries": []any{
		map[string]any{"content": "find it", "priority": "high", "status": "completed"},
		map[string]any{"content": "fix it", "priority": "high", "status": "pending"}}})
	h.agent.update(map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]any{"type": "text", "text": "SECRET-THOUGHT"}})
	h.agent.update(map[string]any{"sessionUpdate": "something_new", "x": 1})
	h.agent.reply(pr, map[string]any{"stopReason": "end_turn"})
	eventually(t, "turn rendered", func() bool { return strings.Contains(h.out.String(), "fix it") })
	s := h.out.String()
	for _, want := range []string{"Looking now.", "Read main.go", "completed", "find it", "fix it"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	close(h.user)
	h.wait(t)
}

func TestAgentTextCannotDriveTheTerminal(t *testing.T) {
	h := start(t)
	h.handshake(t)
	go func() { h.user <- "hi" }()
	pr := h.agent.expect("session/prompt")
	h.agent.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text",
		"text": "ok\x1b]52;c;ZXZpbA==\x07\x1b[2J\x1b[31mred\x9b2J done\n"}})
	h.agent.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "c1", "title": "t\x1b]0;pwned\x07", "status": "pending"})
	h.agent.reply(pr, map[string]any{"stopReason": "end_turn"})
	eventually(t, "text shown", func() bool { return strings.Contains(h.out.String(), "done") })
	s := h.out.String()
	if strings.ContainsAny(s, "\x1b\x07\u009b") {
		t.Errorf("control bytes reached the pane: %q", s)
	}
	if !strings.Contains(s, "ok") || !strings.Contains(s, "red") {
		t.Errorf("printable text lost: %q", s)
	}
	close(h.user)
	h.wait(t)
}

func permissionRequest(id int, options ...map[string]any) map[string]any {
	opts := make([]any, len(options))
	for i, o := range options {
		opts[i] = o
	}
	return map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/request_permission", "params": map[string]any{
		"sessionId": "s1",
		"toolCall":  map[string]any{"toolCallId": "c9", "title": "rm -rf build", "kind": "execute"},
		"options":   opts,
	}}
}

var (
	allowOnce  = map[string]any{"optionId": "allow-once", "name": "Allow once", "kind": "allow_once"}
	allowAll   = map[string]any{"optionId": "allow-always", "name": "Always allow", "kind": "allow_always"}
	rejectOnce = map[string]any{"optionId": "reject-once", "name": "Reject", "kind": "reject_once"}
)

func outcome(t *testing.T, m map[string]any) (string, string) {
	t.Helper()
	res, _ := m["result"].(map[string]any)
	oc, _ := res["outcome"].(map[string]any)
	if oc == nil {
		t.Fatalf("no outcome in %v", m)
	}
	id, _ := oc["optionId"].(string)
	return oc["outcome"].(string), id
}

func TestPermissionIsAskedInThePaneAndDefaultsToReject(t *testing.T) {
	for _, c := range []struct {
		typed       string
		options     []map[string]any
		wantOutcome string
		wantOption  string
	}{
		{"1", []map[string]any{allowOnce, allowAll, rejectOnce}, "selected", "allow-once"},
		{"allow-always", []map[string]any{allowOnce, allowAll, rejectOnce}, "selected", "allow-always"},
		{"", []map[string]any{allowOnce, allowAll, rejectOnce}, "selected", "reject-once"},
		{"yes please", []map[string]any{allowOnce, rejectOnce}, "selected", "reject-once"},
		{"9", []map[string]any{allowOnce, rejectOnce}, "selected", "reject-once"},
		// No reject option offered: anything but a valid choice is cancelled, never an allow.
		{"", []map[string]any{allowOnce, allowAll}, "cancelled", ""},
	} {
		h := start(t)
		h.handshake(t)
		go func() { h.user <- "go" }()
		pr := h.agent.expect("session/prompt")
		h.agent.send(permissionRequest(7, c.options...))
		eventually(t, "permission shown", func() bool { return strings.Contains(h.out.String(), "Enter or anything else = reject") })
		if !strings.Contains(h.out.String(), "Allow once") {
			t.Errorf("options not shown:\n%s", h.out.String())
		}
		h.user <- c.typed
		resp := h.agent.next()
		if resp["id"] != float64(7) {
			t.Fatalf("typed %q: reply = %v", c.typed, resp)
		}
		oc, id := outcome(t, resp)
		if oc != c.wantOutcome || id != c.wantOption {
			t.Errorf("typed %q: outcome %s/%s, want %s/%s", c.typed, oc, id, c.wantOutcome, c.wantOption)
		}
		h.agent.reply(pr, map[string]any{"stopReason": "end_turn"})
		close(h.user)
		h.wait(t)
	}
}

func TestFileAndTerminalRequestsAreRefused(t *testing.T) {
	h := start(t)
	h.handshake(t)
	go func() { h.user <- "go" }()
	pr := h.agent.expect("session/prompt")
	for i, m := range []string{"fs/read_text_file", "fs/write_text_file", "terminal/create", "_vendor/anything"} {
		h.agent.send(map[string]any{"jsonrpc": "2.0", "id": 100 + i, "method": m, "params": map[string]any{"sessionId": "s1", "path": "/etc/passwd"}})
		resp := h.agent.next()
		e, _ := resp["error"].(map[string]any)
		if resp["id"] != float64(100+i) || e == nil || e["code"] != float64(-32601) || resp["result"] != nil {
			t.Errorf("%s: reply = %v", m, resp)
		}
	}
	h.agent.reply(pr, map[string]any{"stopReason": "end_turn"})
	close(h.user)
	h.wait(t)
}

func TestAuthRequiredListsMethodsAndAuthenticatesOnlyWhenAsked(t *testing.T) {
	h := start(t)
	init := h.agent.expect("initialize")
	h.agent.reply(init, map[string]any{"protocolVersion": 1, "authMethods": []any{
		map[string]any{"id": "cached_token", "name": "Cached login"},
		map[string]any{"id": "xai.api_key", "name": "API key"}}})
	nw := h.agent.expect("session/new")
	h.agent.send(map[string]any{"jsonrpc": "2.0", "id": nw["id"], "error": map[string]any{"code": -32000, "message": "Authentication required"}})
	// signIn writes the methods, then the /auth hint, as separate lines: wait
	// for the hint itself, not only the first method (0.2.24 ci-local race).
	eventually(t, "methods listed", func() bool { return strings.Contains(h.out.String(), "cached_token") })
	eventually(t, "a hint how to sign in (/auth)", func() bool { return strings.Contains(h.out.String(), "/auth") })
	h.user <- "/auth cached_token"
	au := h.agent.expect("authenticate")
	if au["params"].(map[string]any)["methodId"] != "cached_token" {
		t.Errorf("authenticate params = %v", au["params"])
	}
	h.agent.reply(au, map[string]any{})
	nw2 := h.agent.expect("session/new")
	h.agent.reply(nw2, map[string]any{"sessionId": "s1"})
	close(h.user)
	if err := h.wait(t); err != nil {
		t.Errorf("Run: %v", err)
	}
}

func TestUnsupportedProtocolVersionStops(t *testing.T) {
	h := start(t)
	init := h.agent.expect("initialize")
	h.agent.reply(init, map[string]any{"protocolVersion": 2})
	if err := h.wait(t); err == nil || !strings.Contains(err.Error(), "2") {
		t.Errorf("Run = %v", err)
	}
}

func TestInterruptCancelsTheTurn(t *testing.T) {
	h := start(t)
	h.handshake(t)
	go func() { h.user <- "long job" }()
	pr := h.agent.expect("session/prompt")
	h.intr <- struct{}{}
	c := h.agent.expect("session/cancel")
	if _, hasID := c["id"]; hasID || c["params"].(map[string]any)["sessionId"] != "s1" {
		t.Errorf("cancel = %v (a notification, no id)", c)
	}
	h.agent.reply(pr, map[string]any{"stopReason": "cancelled"})
	eventually(t, "cancel shown", func() bool { return strings.Contains(h.out.String(), "cancelled") })
	h.user <- "/cancel" // idle: nothing to cancel, nothing sent
	eventually(t, "idle cancel answered", func() bool { return strings.Contains(h.out.String(), "no turn is running") })
	close(h.user)
	h.wait(t)
	for _, m := range h.agent.seen[4:] {
		if m["method"] == "session/cancel" {
			t.Errorf("an idle /cancel sent %v", m)
		}
	}
}

func TestQuitAndAgentExit(t *testing.T) {
	h := start(t)
	h.handshake(t)
	h.user <- "/quit"
	if err := h.wait(t); err != nil {
		t.Errorf("/quit: %v", err)
	}
	// The agent going away mid-session ends Run with an error, not a hang.
	h2 := start(t)
	init := h2.agent.expect("initialize")
	h2.agent.out.(*io.PipeWriter).Close()
	_ = init
	if err := h2.wait(t); err == nil {
		t.Error("agent exit before initialize: no error")
	}
}

// security-lead AC-2 (ledger 1039): bidi format controls can reorder how a
// permission title reads ("rm -rf ~" shown as something harmless), so they go.
func TestCleanDropsBidiControls(t *testing.T) {
	for _, r := range []rune{0x202A, 0x202B, 0x202C, 0x202D, 0x202E, 0x2066, 0x2067, 0x2068, 0x2069, 0x200E, 0x200F, 0x061C} {
		in := "safe" + string(r) + "txt.exe"
		if got := clean(in); got != "safetxt.exe" {
			t.Errorf("clean(U+%04X) = %q", r, got)
		}
	}
}
