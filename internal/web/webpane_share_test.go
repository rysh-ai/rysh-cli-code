// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// shareBrowser is a fake pane browser: it answers the frame probe and the
// screenshot, and records every other action.
type shareBrowser struct {
	mu      sync.Mutex
	actions []string
	closed  atomic.Int32
}

func (f *shareBrowser) Do(action string, params json.RawMessage) (json.RawMessage, string, error) {
	switch {
	case action == "execute_js" && strings.Contains(string(params), "location.href"): // the frame probe
		return json.RawMessage(`{"result":"{\"url\":\"http://example.test/\",\"title\":\"t\",\"w\":1000,\"h\":500}"}`), "", nil
	case action == "screenshot":
		return nil, "AAAA", nil
	}
	f.mu.Lock()
	f.actions = append(f.actions, action)
	f.mu.Unlock()
	return nil, "", nil
}
func (f *shareBrowser) Close() { f.closed.Add(1) }

func (f *shareBrowser) actionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.actions)
}

func newWebPaneShareServer(t *testing.T, reg *browserpane.Registry, launch func(dir, url string) (browserpane.Browser, error)) (*Server, int) {
	t.Helper()
	nc := startInProcessNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	port := freePort(t)
	s := NewServer(port, "wps-session", pub, nc, pub.Codecs())
	s.SetHost("127.0.0.1")
	s.SetControl(true)
	s.SetWorkspaceInfo(t.TempDir(), "ws")
	s.browserReg = reg
	s.webPaneLaunch = launch
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	waitForHTTP(t, fmt.Sprintf("http://127.0.0.1:%d/health", port))
	return s, port
}

// dialStreamWS connects as a content-plane client (the web UI), which is who
// receives webpane_frame.
func dialStreamWS(t *testing.T, port int) *websocket.Conn {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws?stream=1", port), controlSecretHeaders())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// readPaneFrame reads webpane_frame for paneID until ok accepts one.
func readPaneFrame(t *testing.T, conn *websocket.Conn, paneID string, ok func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		f := readWSType(t, conn, "webpane_frame", time.Until(deadline))
		if f["pane_id"] == paneID && ok(f) {
			return f
		}
	}
	t.Fatalf("no matching webpane_frame for %s", paneID)
	return nil
}

// readPaneError reads webpane_error until one mentions want. The error is a
// broadcast (docs/ws-protocol.md), so a client also sees other clients' errors.
func readPaneError(t *testing.T, conn *websocket.Conn, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var seen []string
	for time.Now().Before(deadline) {
		e := readWSType(t, conn, "webpane_error", time.Until(deadline))
		msg, _ := e["error"].(string)
		if strings.Contains(msg, want) {
			return
		}
		seen = append(seen, msg)
	}
	t.Fatalf("no webpane_error mentioning %q (saw %q)", want, seen)
}

func waitPane(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func clickCmd(paneID string) map[string]any {
	return map[string]any{"pane_id": paneID, "kind": "click", "x": 10.0, "y": 10.0, "display_width": 1000.0, "display_height": 500.0}
}

// Design 120 S1: a web pane opened on a pane whose agent browser already runs
// attaches to it (no second launch), and closing the web pane leaves the
// agent's browser running. Frames name the controller and the watchers (B-7).
func TestWebPaneSharesThePaneBrowser(t *testing.T) {
	reg := browserpane.New()
	agentBrowser := &shareBrowser{}
	agentLease, err := reg.Acquire("p1", "default", func() (browserpane.Browser, error) { return agentBrowser, nil })
	if err != nil {
		t.Fatal(err)
	}
	var launches atomic.Int32
	_, port := newWebPaneShareServer(t, reg, func(string, string) (browserpane.Browser, error) {
		launches.Add(1)
		return &shareBrowser{}, nil
	})

	conn := dialStreamWS(t, port)
	sendWSCommand(t, conn, "webpane_open", map[string]any{"pane_id": "p1", "profile": ""})
	f := readPaneFrame(t, conn, "p1", func(map[string]any) bool { return true })
	if n := launches.Load(); n != 0 {
		t.Fatalf("web pane launched %d browsers for a pane whose browser runs", n)
	}
	if f["controller"] != "agent" {
		t.Fatalf("frame controller = %v, want agent", f["controller"])
	}
	if w, _ := f["watchers"].([]any); len(w) != 1 {
		t.Fatalf("frame watchers = %v, want one watcher", f["watchers"])
	}

	sendWSCommand(t, conn, "webpane_close", map[string]any{"pane_id": "p1"})
	waitPane(t, "the watcher to leave", func() bool { return len(reg.Watchers("p1")) == 0 })
	if agentBrowser.closed.Load() != 0 || !reg.Has("p1") {
		t.Fatal("closing the web pane closed the agent's browser")
	}
	agentLease.Release()
	if agentBrowser.closed.Load() != 1 {
		t.Fatal("last holder released but the browser stayed open")
	}
}

// The pane's control lock over /ws (design 120 "Take control"): input needs
// the lock, taken explicitly; the agent is refused while a viewer drives; a
// second viewer's input and take-control fail visibly; release and the
// holder's disconnect hand control back.
func TestWebPaneInputNeedsTheControlLock(t *testing.T) {
	reg := browserpane.New()
	fb := &shareBrowser{}
	s, port := newWebPaneShareServer(t, reg, func(string, string) (browserpane.Browser, error) { return fb, nil })
	s.webPaneControlGrace = 100 * time.Millisecond // S3: a disconnect hands control back after the grace

	a := dialStreamWS(t, port)
	b := dialStreamWS(t, port)
	sendWSCommand(t, a, "webpane_open", map[string]any{"pane_id": "p1"})
	readPaneFrame(t, a, "p1", func(map[string]any) bool { return true })
	sendWSCommand(t, b, "webpane_open", map[string]any{"pane_id": "p1"})
	waitPane(t, "two watchers", func() bool { return len(reg.Watchers("p1")) == 2 })

	// Input without the lock is refused visibly and changes nothing.
	sendWSCommand(t, a, "webpane_input", clickCmd("p1"))
	readPaneError(t, a, "take control")
	if reg.Controller("p1") != "agent" {
		t.Fatal("input without the lock took control")
	}

	sendWSCommand(t, a, "webpane_take_control", map[string]any{"pane_id": "p1"})
	waitPane(t, "viewer a to take control", func() bool { return strings.HasPrefix(reg.Controller("p1"), "user:") })
	sendWSCommand(t, a, "webpane_input", clickCmd("p1"))
	if err := reg.AgentMayAct("p1"); err == nil {
		t.Fatal("agent may act while a viewer holds control")
	}
	f := readPaneFrame(t, a, "p1", func(f map[string]any) bool { s, _ := f["controller"].(string); return strings.HasPrefix(s, "user:") })
	holder := f["controller"]

	waitPane(t, "viewer a's click to reach the browser", func() bool { return fb.actionCount() == 1 })
	before := fb.actionCount()
	sendWSCommand(t, b, "webpane_input", clickCmd("p1"))
	readPaneError(t, b, "another viewer")
	time.Sleep(200 * time.Millisecond) // a wrongly forwarded input would land by now
	if after := fb.actionCount(); after != before {
		t.Fatal("a refused viewer's input reached the browser")
	}
	if reg.Controller("p1") != holder {
		t.Fatalf("controller changed to %q after a refused input", reg.Controller("p1"))
	}

	sendWSCommand(t, a, "webpane_release", map[string]any{"pane_id": "p1"})
	waitPane(t, "release to hand control back", func() bool { return reg.Controller("p1") == "agent" })

	sendWSCommand(t, b, "webpane_take_control", map[string]any{"pane_id": "p1"})
	waitPane(t, "viewer b to take control", func() bool { return reg.Controller("p1") != "agent" })
	sendWSCommand(t, a, "webpane_take_control", map[string]any{"pane_id": "p1"})
	readPaneError(t, a, "already taken")
	b.Close()
	waitPane(t, "disconnect to hand control back", func() bool { return reg.Controller("p1") == "agent" })
	waitPane(t, "the disconnected watcher to leave", func() bool { return len(reg.Watchers("p1")) == 1 })
}

// agentAsk publishes an agent browser_action for paneID on the bus (what the
// pane's browser_action tool and `rysh mcp serve` send) and returns the reply,
// or ok=false when nobody answered within wait.
func agentAsk(t *testing.T, s *Server, paneID, reqID, action string, wait time.Duration) (resp msg.MsgBrowserActionResponse, ok bool) {
	t.Helper()
	got := make(chan msg.MsgBrowserActionResponse, 4)
	sub, err := s.nc.Subscribe(msg.T("pane", paneID, "browser", "response"), func(m *nats.Msg) {
		var env struct {
			TypeTag string          `json:"t"`
			Payload json.RawMessage `json:"p"`
		}
		var r msg.MsgBrowserActionResponse
		if json.Unmarshal(m.Data, &env) == nil && env.TypeTag == "MsgBrowserActionResponse" && json.Unmarshal(env.Payload, &r) == nil && r.RequestID == reqID {
			got <- r
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	_ = s.nc.Flush()
	if err := s.pub.Send(msg.T("pane", paneID, "browser", "request"), &msg.MsgBrowserActionRequest{RequestID: reqID, Action: action, Params: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-got:
		return r, true
	case <-time.After(wait):
		return msg.MsgBrowserActionResponse{}, false
	}
}

// Design 120 S1, one executor: with the pane's browser held by the web pane
// only (a phone or a browser tab watching, no headless executor), the web
// server executes the agent's browser_action on that SAME browser, honours the
// control lock, and the next frame shows it. When the headless executor has
// claimed the pane, the server leaves the request to it.
func TestWebServerExecutesAgentActionsOnThePaneBrowser(t *testing.T) {
	reg := browserpane.New()
	fb := &shareBrowser{}
	s, port := newWebPaneShareServer(t, reg, func(string, string) (browserpane.Browser, error) { return fb, nil })
	conn := dialStreamWS(t, port)
	sendWSCommand(t, conn, "webpane_open", map[string]any{"pane_id": "p1"})
	readPaneFrame(t, conn, "p1", func(map[string]any) bool { return true })

	r, ok := agentAsk(t, s, "p1", "a1", "get_text", 3*time.Second)
	if !ok || !r.Success {
		t.Fatalf("agent action on a web-pane-only browser: answered=%v success=%v err=%q", ok, r.Success, r.Error)
	}
	if fb.actionCount() != 1 {
		t.Fatalf("the agent action reached the pane browser %d times, want 1", fb.actionCount())
	}
	readPaneFrame(t, conn, "p1", func(map[string]any) bool { return true }) // the frame after the action

	if err := reg.TakeControl("p1", "dev-a"); err != nil {
		t.Fatal(err)
	}
	r, ok = agentAsk(t, s, "p1", "a2", "get_text", 3*time.Second)
	if !ok || r.Success || !strings.Contains(r.Error, "user control") {
		t.Fatalf("agent action under user control: answered=%v success=%v err=%q, want a visible refusal", ok, r.Success, r.Error)
	}
	reg.ReleaseControl("p1", "dev-a")

	release := reg.ClaimAgentExecutor("p1")
	defer release()
	if r, ok := agentAsk(t, s, "p1", "a3", "get_text", 500*time.Millisecond); ok {
		t.Fatalf("the web server answered (%+v) a pane whose headless executor runs: two executors", r)
	}
	if fb.actionCount() != 1 {
		t.Fatal("the web server ran an action for a pane the headless executor owns")
	}

	if r, ok := agentAsk(t, s, "p-none", "a4", "get_text", 500*time.Millisecond); ok {
		t.Fatalf("the web server answered (%+v) for a pane it has no browser for", r)
	}
}

// The control lock tells the taker it holds it (B-7: the client cannot know
// its own holder id): webpane_control goes to that connection only, with
// yours true on take and false on release; a refused take gets none.
func TestWebPaneControlIsAnsweredToTheTakerOnly(t *testing.T) {
	reg := browserpane.New()
	_, port := newWebPaneShareServer(t, reg, func(string, string) (browserpane.Browser, error) { return &shareBrowser{}, nil })
	a := dialStreamWS(t, port)
	b := dialStreamWS(t, port)
	sendWSCommand(t, a, "webpane_open", map[string]any{"pane_id": "p1"})
	readPaneFrame(t, a, "p1", func(map[string]any) bool { return true })
	sendWSCommand(t, b, "webpane_open", map[string]any{"pane_id": "p1"})
	waitPane(t, "two watchers", func() bool { return len(reg.Watchers("p1")) == 2 })

	sendWSCommand(t, a, "webpane_take_control", map[string]any{"pane_id": "p1"})
	ctl := readWSType(t, a, "webpane_control", 5*time.Second)
	if ctl["pane_id"] != "p1" || ctl["yours"] != true || ctl["controller"] != reg.Controller("p1") || !strings.HasPrefix(reg.Controller("p1"), "user:") {
		t.Fatalf("webpane_control to the taker = %v (registry %s)", ctl, reg.Controller("p1"))
	}

	sendWSCommand(t, b, "webpane_take_control", map[string]any{"pane_id": "p1"})
	readPaneError(t, b, "already taken")
	sendWSCommand(t, a, "webpane_release", map[string]any{"pane_id": "p1"})
	ctl = readWSType(t, a, "webpane_control", 5*time.Second)
	if ctl["yours"] != false || ctl["controller"] != "agent" {
		t.Fatalf("webpane_control after release = %v", ctl)
	}
	// b saw neither answer: its next webpane_control would be its own take.
	sendWSCommand(t, b, "webpane_take_control", map[string]any{"pane_id": "p1"})
	if ctl := readWSType(t, b, "webpane_control", 5*time.Second); ctl["yours"] != true {
		t.Fatalf("b's first webpane_control = %v, want its own take (it saw a's)", ctl)
	}
}
