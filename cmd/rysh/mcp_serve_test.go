// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/board"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/mcpserve"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/timeline"
)

// fakeSession is the session as `rysh mcp serve` sees it, with every write
// recorded so a test can prove what did NOT happen.
type fakeSession struct {
	mu       sync.Mutex
	snap     *domain.WorkspaceSnapshot
	screens  map[string]*msg.MsgPaneVTReply
	outputs  map[string]*domain.PaneSnapshot
	board    *board.QueryReply
	humanoid []msg.HumanoidInfo
	procs    chan msg.MsgPaneProcess

	gateResp *msg.MsgCLIResponse
	gateErr  error
	gates    []msg.MsgCLIMCPGate
	sends    []string // "<pane>|<mode>|<text>"
	posts    []string
	channel  []msg.MsgHumanoidMCPSend
	chReply  *msg.MsgHumanoidMCPSendReply
	commands []string // "<pane>|<command>"
	stops    []string // "<pane>|<key bytes in hex>"

	models      []mcpserve.Model
	transcripts map[string][]timeline.Event // by claude session id
	asked       []string                    // session ids Transcript was asked for
	known       []string                    // registered values the fake daemon redacts
	redacts     int
	redactErr   error
}

func (f *fakeSession) Snapshot(context.Context) (*domain.WorkspaceSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.snap == nil {
		return nil, errors.New("no session")
	}
	b, _ := json.Marshal(f.snap)
	var cp domain.WorkspaceSnapshot
	_ = json.Unmarshal(b, &cp)
	return &cp, nil
}
func (f *fakeSession) setSnap(s *domain.WorkspaceSnapshot) { f.mu.Lock(); f.snap = s; f.mu.Unlock() }
func (f *fakeSession) PaneOutput(_ context.Context, id string) (*domain.PaneSnapshot, error) {
	if p, ok := f.outputs[id]; ok {
		return p, nil
	}
	return nil, errors.New("no pane")
}
func (f *fakeSession) PaneScreen(_ context.Context, id string) (*msg.MsgPaneVTReply, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.screens[id]; ok {
		return s, nil
	}
	return &msg.MsgPaneVTReply{PaneID: id}, nil
}
func (f *fakeSession) Board(context.Context, string, int) (*board.QueryReply, error) {
	if f.board == nil {
		return nil, board.ErrNoRecorder
	}
	return f.board, nil
}
func (f *fakeSession) Humanoids(context.Context) ([]msg.HumanoidInfo, error) { return f.humanoid, nil }
func (f *fakeSession) WatchProcess(context.Context, string) (<-chan msg.MsgPaneProcess, func(), error) {
	if f.procs == nil {
		f.procs = make(chan msg.MsgPaneProcess, 4)
	}
	return f.procs, func() {}, nil
}
func (f *fakeSession) Gate(_ context.Context, req *msg.MsgCLIMCPGate) (*msg.MsgCLIResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gates = append(f.gates, *req)
	if f.gateErr != nil {
		return nil, f.gateErr
	}
	if f.gateResp != nil {
		return f.gateResp, nil
	}
	return &msg.MsgCLIResponse{OK: true}, nil
}
func (f *fakeSession) SendInput(_ context.Context, pane, text, mode string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends = append(f.sends, pane+"|"+mode+"|"+text)
	return nil
}
func (f *fakeSession) InterruptPane(_ context.Context, pane string, key []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, fmt.Sprintf("%s|%x", pane, key))
	return nil
}
func (f *fakeSession) BoardPost(_ context.Context, as, text, thread, _ string) (*msg.MsgCLIResponse, error) {
	f.posts = append(f.posts, as+"|"+thread+"|"+text)
	return &msg.MsgCLIResponse{OK: true, ID: "t1", Output: "posted"}, nil
}
func (f *fakeSession) ChannelSend(_ context.Context, _ string, req *msg.MsgHumanoidMCPSend) (*msg.MsgHumanoidMCPSendReply, error) {
	f.channel = append(f.channel, *req)
	if f.chReply != nil {
		return f.chReply, nil
	}
	return &msg.MsgHumanoidMCPSendReply{Outcome: "sent", Governance: "ai"}, nil
}
func (f *fakeSession) RyshCommand(_ context.Context, pane, command string) (*msg.MsgCLIResponse, error) {
	f.commands = append(f.commands, pane+"|"+command)
	return &msg.MsgCLIResponse{OK: true, ID: "new-pane", Output: "created"}, nil
}

func (f *fakeSession) Models(context.Context) ([]mcpserve.Model, error) { return f.models, nil }
func (f *fakeSession) Transcript(_ context.Context, sessionID string) ([]timeline.Event, error) {
	f.asked = append(f.asked, sessionID)
	evs, ok := f.transcripts[sessionID]
	if !ok {
		return nil, errors.New("no transcript")
	}
	return evs, nil
}

func fixtureSession() *fakeSession {
	return &fakeSession{
		snap: &domain.WorkspaceSnapshot{
			ActivePaneID: "p-shell",
			Tabs: []domain.TabSnapshot{{
				ID: "t1", Title: "work",
				Lanes: []domain.LaneSnapshot{{ID: "l1", PaneGroups: []domain.PaneGroupSnapshot{{
					ID: "g1",
					Panes: []domain.PaneSnapshot{
						{ID: "p-shell", Title: "pane-1", Mode: "shell", Status: "idle",
							ShellHistory: []string{"export AWS_SECRET=never-shown"}, Meta: map[string]string{"note": "private"}},
						{ID: "p-busy", Title: "pane-2", GivenName: "builder", Mode: "shell", Program: "claude",
							Meta: map[string]string{"claude.session_id": "0b6b5c1e-2f3a-4d5e-8f90-123456789abc"}},
						{ID: "p-quiet", Title: "pane-3", GivenName: "reviewer", Mode: "shell", Program: "claude"},
						{ID: "p-ask", Title: "pane-4", GivenName: "asker", Mode: "shell", Program: "codex",
							Meta: map[string]string{domain.PaneMetaAttention: domain.AttentionNeedsYou, domain.PaneMetaAttentionReason: domain.AttentionReasonApproval}},
						{ID: "p-make", Title: "pane-5", Mode: "shell", Program: "make"},
					},
				}}}},
			}},
		},
		screens: map[string]*msg.MsgPaneVTReply{
			"p-busy":  {PaneID: "p-busy", Interactive: true, Screen: []string{"\x1b[1mthinking\x1b[0m", "* Working… (esc to interrupt)"}},
			"p-quiet": {PaneID: "p-quiet", Interactive: true, Screen: []string{"> ", "? for shortcuts"}},
		},
		outputs: map[string]*domain.PaneSnapshot{
			"p-shell": {ID: "p-shell", Output: "one\ntwo\n\x1b[31mthree\x1b[0m\n"},
		},
	}
}

func callTool(t *testing.T, tools *mcpserve.Tools, name, args string) (map[string]any, string, bool) {
	t.Helper()
	text, isErr := tools.Call(context.Background(), name, json.RawMessage(args))
	var out map[string]any
	_ = json.Unmarshal([]byte(text), &out)
	return out, text, isErr
}

func toolNames(tools *mcpserve.Tools) []string {
	var names []string
	for _, s := range tools.Specs() {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	return names
}

func TestMCPServeListsOnlyReadToolsByDefault(t *testing.T) {
	got := strings.Join(toolNames(mcpserve.New(fixtureSession(), false)), ",")
	want := "list_channels,list_models,list_panes,read_board,read_pane,read_transcript,search_chats,wait_for_pane_state"
	if got != want {
		t.Fatalf("read-only tools/list = %s, want %s", got, want)
	}
	got = strings.Join(toolNames(mcpserve.New(fixtureSession(), true)), ",")
	want = "archive_pane,board_post,channel_send,list_channels,list_models,list_panes,read_board,read_pane,read_transcript,search_chats,send_input,start_pane,stop_pane,unarchive_pane,wait_for_pane_state"
	if got != want {
		t.Fatalf("--allow-write tools/list = %s, want %s", got, want)
	}
}

func TestMCPServeWriteToolDisabledNeverReachesSession(t *testing.T) {
	f := fixtureSession()
	tools := mcpserve.New(f, false)
	for _, name := range []string{"send_input", "board_post", "channel_send", "start_pane", "stop_pane"} {
		_, text, isErr := callTool(t, tools, name, `{"pane":"p-shell","as_pane":"p-shell","input":"ls","text":"hi","humanoid":"h","channel":"slack","to":"u","kind":"shell"}`)
		if !isErr || !strings.Contains(text, "--allow-write") {
			t.Fatalf("%s without --allow-write: isErr=%v text=%q", name, isErr, text)
		}
	}
	if len(f.gates)+len(f.sends)+len(f.posts)+len(f.channel)+len(f.commands)+len(f.stops) != 0 {
		t.Fatalf("a disabled write touched the session: gates=%d sends=%d posts=%d channel=%d commands=%d",
			len(f.gates), len(f.sends), len(f.posts), len(f.channel), len(f.commands))
	}
}

func TestMCPServeGateRefusalStopsTheWrite(t *testing.T) {
	f := fixtureSession()
	f.gateResp = &msg.MsgCLIResponse{OK: false, Error: "policy: approval.always_gate[0] gates mcp_send_input"}
	tools := mcpserve.New(f, true)
	_, text, isErr := callTool(t, tools, "send_input", `{"pane":"builder","input":"rm -rf build"}`)
	if !isErr || !strings.Contains(text, "approval.always_gate[0]") {
		t.Fatalf("refused gate: isErr=%v text=%q", isErr, text)
	}
	if len(f.sends) != 0 {
		t.Fatalf("a refused gate still sent: %v", f.sends)
	}
	for _, name := range []string{"board_post", "channel_send", "start_pane"} {
		_, _, isErr := callTool(t, tools, name, `{"as_pane":"p-shell","text":"hi","humanoid":"h","channel":"slack","to":"u","kind":"shell"}`)
		if !isErr {
			t.Fatalf("%s ran past a refused gate", name)
		}
	}
	if len(f.posts)+len(f.channel)+len(f.commands) != 0 {
		t.Fatalf("a refused gate still acted: posts=%v channel=%v commands=%v", f.posts, f.channel, f.commands)
	}
}

func TestMCPServeGateUnansweredFailsClosed(t *testing.T) {
	f := fixtureSession()
	f.gateErr = errors.New("timeout waiting for reply")
	_, text, isErr := callTool(t, mcpserve.New(f, true), "send_input", `{"pane":"p-shell","input":"ls"}`)
	if !isErr || !strings.Contains(text, "refusing") {
		t.Fatalf("unanswered gate: isErr=%v text=%q", isErr, text)
	}
	if len(f.sends) != 0 {
		t.Fatalf("an unanswered gate still sent: %v", f.sends)
	}
}

func TestMCPServeSendInputGatesWhatWouldBeTyped(t *testing.T) {
	f := fixtureSession()
	tools := mcpserve.New(f, true)
	if _, text, isErr := callTool(t, tools, "send_input", `{"pane":"builder","input":"go test ./..."}`); isErr {
		t.Fatalf("send_input: %s", text)
	}
	if len(f.gates) != 1 {
		t.Fatalf("gates = %d, want 1", len(f.gates))
	}
	g := f.gates[0]
	if g.Tool != "send_input" || g.Caller != "mcp" || g.Target != "p-busy" || g.ShellCommand != "go test ./..." {
		t.Fatalf("gate request = %+v", g)
	}
	if len(f.sends) != 1 || f.sends[0] != "p-busy|shell|go test ./..." {
		t.Fatalf("sends = %v (given-name must resolve to the pane id)", f.sends)
	}
	if _, text, isErr := callTool(t, tools, "send_input", `{"pane":"p-quiet","input":"review it","mode":"prompt"}`); isErr {
		t.Fatalf("prompt send: %s", text)
	}
	if f.gates[1].ShellCommand != "" {
		t.Fatalf("a prompt is not a shell command: %+v", f.gates[1])
	}
	if _, _, isErr := callTool(t, tools, "send_input", `{"pane":"nope","input":"ls"}`); !isErr {
		t.Fatal("an unknown pane must fail")
	}
}

func TestMCPServeListPanesStatesAndNoPrivateFields(t *testing.T) {
	out, text, isErr := callTool(t, mcpserve.New(fixtureSession(), false), "list_panes", `{}`)
	if isErr {
		t.Fatal(text)
	}
	for _, forbidden := range []string{"AWS_SECRET", "never-shown", "private", "meta", "history"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("list_panes leaked %q: %s", forbidden, text)
		}
	}
	got := map[string]string{}
	kinds := map[string]string{}
	for _, tab := range out["tabs"].([]any) {
		for _, p := range tab.(map[string]any)["panes"].([]any) {
			pm := p.(map[string]any)
			got[pm["id"].(string)] = pm["state"].(string)
			kinds[pm["id"].(string)] = pm["kind"].(string)
		}
	}
	want := map[string]string{"p-shell": "idle", "p-busy": "working", "p-quiet": "idle", "p-ask": "needs-you", "p-make": "working"}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("state[%s] = %q, want %q", id, got[id], w)
		}
	}
	if kinds["p-busy"] != "claude" || kinds["p-ask"] != "codex" || kinds["p-shell"] != "shell" || kinds["p-make"] != "program" {
		t.Errorf("kinds = %v", kinds)
	}
}

func TestMCPServeReadPane(t *testing.T) {
	tools := mcpserve.New(fixtureSession(), false)
	out, text, isErr := callTool(t, tools, "read_pane", `{"pane":"builder"}`)
	if isErr || out["source"] != "screen" || !strings.Contains(text, "esc to interrupt") || strings.Contains(text, "\\u001b") {
		t.Fatalf("screen read: isErr=%v %s", isErr, text)
	}
	out, text, isErr = callTool(t, tools, "read_pane", `{"pane":"p-shell","lines":2}`)
	if isErr || out["source"] != "output" {
		t.Fatalf("output read: %s", text)
	}
	lines := out["lines"].([]any)
	if len(lines) != 2 || lines[0] != "two" || lines[1] != "three" {
		t.Fatalf("last 2 lines = %v", lines)
	}
}

func TestMCPServeReadBoardNoRecorderIsAnError(t *testing.T) {
	f := fixtureSession()
	tools := mcpserve.New(f, false)
	if _, text, isErr := callTool(t, tools, "read_board", `{}`); !isErr || !strings.Contains(text, "recorder") {
		t.Fatalf("no recorder must not read as an empty board: %s", text)
	}
	f.board = &board.QueryReply{Threads: []board.Thread{{Key: "p-busy/1",
		Root:    &msg.MsgBoardPost{PaneID: "p-busy", Persona: "builder", Text: "build green", TS: 1},
		Replies: []*msg.MsgBoardPost{{PaneID: "p-quiet", Persona: "reviewer", Text: "ack", TS: 2}}}}}
	_, text, isErr := callTool(t, tools, "read_board", `{"limit":5}`)
	if isErr || !strings.Contains(text, "build green") || !strings.Contains(text, "ack") {
		t.Fatalf("board read: %s", text)
	}
}

func TestMCPServeListChannels(t *testing.T) {
	f := fixtureSession()
	f.humanoid = []msg.HumanoidInfo{{Name: "support", Active: true, SystemPrompt: "do-not-leak-this-prompt",
		Channels: []msg.ChannelStatus{{Type: "slack", Connected: true, Governance: "human"}}}}
	_, text, isErr := callTool(t, mcpserve.New(f, false), "list_channels", `{}`)
	if isErr || !strings.Contains(text, `"governance": "human"`) || !strings.Contains(text, "support") {
		t.Fatalf("list_channels: %s", text)
	}
	if strings.Contains(text, "do-not-leak-this-prompt") {
		t.Fatalf("list_channels leaked the system prompt: %s", text)
	}
}

func TestMCPServeChannelSendReportsTheDraft(t *testing.T) {
	f := fixtureSession()
	f.chReply = &msg.MsgHumanoidMCPSendReply{Outcome: "drafted", Governance: "human", Queued: 1}
	out, text, isErr := callTool(t, mcpserve.New(f, true), "channel_send", `{"humanoid":"support","channel":"slack","to":"C1","text":"hello"}`)
	if isErr || out["outcome"] != "drafted" {
		t.Fatalf("channel_send: %s", text)
	}
	if len(f.gates) != 1 || f.gates[0].Target != "support/slack" || f.gates[0].ShellCommand != "" {
		t.Fatalf("gate = %+v", f.gates)
	}
	if len(f.channel) != 1 || f.channel[0].Content != "hello" || f.channel[0].RecipientID != "C1" {
		t.Fatalf("channel request = %+v", f.channel)
	}
}

func TestMCPServeStartPaneUsesTheCommandTable(t *testing.T) {
	f := fixtureSession()
	tools := mcpserve.New(f, true)
	for _, c := range []struct{ args, want string }{
		{`{"kind":"shell"}`, "|pane new"},
		{`{"kind":"claude","prompt":"fix the flaky test","near_pane":"builder"}`, "p-busy|pane new --claude fix the flaky test"},
		{`{"kind":"agent","agent":"reviewer-bot"}`, "|agent spawn reviewer-bot"},
	} {
		if _, text, isErr := callTool(t, tools, "start_pane", c.args); isErr {
			t.Fatalf("%s: %s", c.args, text)
		}
		if got := f.commands[len(f.commands)-1]; got != c.want {
			t.Fatalf("%s ran %q, want %q", c.args, got, c.want)
		}
	}
	for _, bad := range []string{
		`{"kind":"claude","prompt":"line one\nline two"}`,
		`{"kind":"claude","prompt":"x ##secret list"}`,
		`{"kind":"agent","agent":"a b"}`,
		`{"kind":"vim"}`,
	} {
		n := len(f.commands)
		if _, _, isErr := callTool(t, tools, "start_pane", bad); !isErr || len(f.commands) != n {
			t.Fatalf("%s must be refused before it runs", bad)
		}
	}
}

func TestMCPServeWaitForPaneState(t *testing.T) {
	f := fixtureSession()
	tools := mcpserve.New(f, false)
	tools.Poll = 10 * time.Millisecond

	// Already there.
	out, text, _ := callTool(t, tools, "wait_for_pane_state", `{"pane":"asker","state":"needs-you","timeout_seconds":1}`)
	if out["reached"] != true {
		t.Fatalf("needs-you now: %s", text)
	}
	// Times out.
	out, text, _ = callTool(t, tools, "wait_for_pane_state", `{"pane":"builder","state":"idle","timeout_seconds":0.1}`)
	if out["reached"] != false || out["state"] != "working" {
		t.Fatalf("timeout: %s", text)
	}
	// Reaches idle when the screen settles.
	go func() {
		time.Sleep(50 * time.Millisecond)
		f.mu.Lock()
		f.screens["p-busy"] = &msg.MsgPaneVTReply{PaneID: "p-busy", Interactive: true, Screen: []string{"> "}}
		f.mu.Unlock()
	}()
	out, text, _ = callTool(t, tools, "wait_for_pane_state", `{"pane":"builder","state":"idle","timeout_seconds":5}`)
	if out["reached"] != true || out["state"] != "idle" {
		t.Fatalf("idle: %s", text)
	}
	// Exited on the daemon's exit event.
	f.procs = make(chan msg.MsgPaneProcess, 1)
	go func() {
		time.Sleep(30 * time.Millisecond)
		f.procs <- msg.MsgPaneProcess{PaneID: "p-make", Event: "exit", Program: "make"}
	}()
	out, text, _ = callTool(t, tools, "wait_for_pane_state", `{"pane":"p-make","state":"exited","timeout_seconds":5}`)
	if out["reached"] != true || out["state"] != "exited" {
		t.Fatalf("exited: %s", text)
	}
	if _, _, isErr := callTool(t, tools, "wait_for_pane_state", `{"pane":"builder","state":"asleep"}`); !isErr {
		t.Fatal("an unknown state must fail")
	}
}

// Over the real stdio loop: tools/list says exactly what is enabled, and a
// call that waits does not hold up the calls behind it.
func TestMCPServeOverStdio(t *testing.T) {
	f := fixtureSession()
	tools := mcpserve.New(f, false)
	tools.Poll = 10 * time.Millisecond
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- serveStdioMCP(inR, outW, stdioMCPServer{name: "rysh", tools: func() any { return tools.Specs() }, call: tools.Call, callTimeout: 10 * time.Second})
		outW.Close()
	}()
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	next := func() map[string]any {
		t.Helper()
		if !sc.Scan() {
			t.Fatal("no reply")
		}
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	write := func(s string) { _, _ = io.WriteString(inW, s+"\n") }

	write(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	if next()["result"].(map[string]any)["serverInfo"].(map[string]any)["name"] != "rysh" {
		t.Fatal("serverInfo name")
	}
	write(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	listed := next()["result"].(map[string]any)["tools"].([]any)
	if len(listed) != len(mcpserve.ReadToolSpecs) {
		t.Fatalf("read-only server listed %d tools, want %d", len(listed), len(mcpserve.ReadToolSpecs))
	}

	write(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"wait_for_pane_state","arguments":{"pane":"builder","state":"idle","timeout_seconds":2}}}`)
	write(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_panes","arguments":{}}}`)
	first := next()
	if first["id"].(float64) != 4 {
		t.Fatalf("list_panes waited behind wait_for_pane_state: first reply id %v", first["id"])
	}
	if second := next(); second["id"].(float64) != 3 {
		t.Fatalf("second reply id %v", second["id"])
	}
	inW.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop on EOF")
	}
}

// C3-ON verb parity (Conductor list_models): the session's model catalogue,
// disabled and non-runnable models included but marked, nothing else.
func TestMCPServeListModels(t *testing.T) {
	f := fixtureSession()
	f.models = []mcpserve.Model{
		{Ref: "anthropic/opus", Model: "claude-opus-5-5", Enabled: true, Runnable: true},
		{Ref: "openai/old", Model: "gpt-x", Enabled: false, Runnable: true},
	}
	out, text, isErr := callTool(t, mcpserve.New(f, false), "list_models", `{}`)
	if isErr {
		t.Fatalf("list_models: %s", text)
	}
	ms, _ := out["models"].([]any)
	if len(ms) != 2 {
		t.Fatalf("models = %s", text)
	}
	first := ms[0].(map[string]any)
	if first["ref"] != "anthropic/opus" || first["model"] != "claude-opus-5-5" || first["enabled"] != true {
		t.Fatalf("first model = %v", first)
	}
	if ms[1].(map[string]any)["enabled"] != false {
		t.Fatalf("a disabled model must read enabled=false: %s", text)
	}
	if len(f.commands) != 0 || len(f.gates) != 0 {
		t.Fatalf("a read ran a command or a gate: %v %v", f.commands, f.gates)
	}
}

// C3-ON verb parity (Conductor transcript read): a claude pane's own
// transcript as timeline summaries, newest last, capped; never the session id
// itself (pane meta stays private), and never for a pane that is not claude.
func TestMCPServeReadTranscript(t *testing.T) {
	f := fixtureSession()
	sid := "0b6b5c1e-2f3a-4d5e-8f90-123456789abc"
	var evs []timeline.Event
	for i := 0; i < 250; i++ {
		evs = append(evs, timeline.Event{ID: fmt.Sprint(i), At: int64(i), Kind: timeline.KindReply, Agent: timeline.AgentMain, Summary: fmt.Sprint("reply ", i)})
	}
	f.transcripts = map[string][]timeline.Event{sid: evs}
	tools := mcpserve.New(f, false)

	out, text, isErr := callTool(t, tools, "read_transcript", `{"pane":"builder","limit":3}`)
	if isErr {
		t.Fatalf("read_transcript: %s", text)
	}
	got, _ := out["events"].([]any)
	if len(got) != 3 || got[2].(map[string]any)["summary"] != "reply 249" || got[0].(map[string]any)["summary"] != "reply 247" {
		t.Fatalf("last 3 events = %s", text)
	}
	if strings.Contains(text, sid) {
		t.Fatalf("read_transcript leaked the claude session id: %s", text)
	}
	out, text, _ = callTool(t, tools, "read_transcript", `{"pane":"builder"}`)
	if got, _ := out["events"].([]any); len(got) != 30 {
		t.Fatalf("default window = %d events, want 30: %s", len(got), text)
	}
	if _, text, isErr := callTool(t, tools, "read_transcript", `{"pane":"builder","limit":1000}`); !isErr {
		t.Fatalf("limit 1000 is over the cap (200) and must be refused: %s", text)
	}

	for _, pane := range []string{"p-shell", "asker", "reviewer"} {
		f.asked = nil
		_, text, isErr := callTool(t, tools, "read_transcript", `{"pane":"`+pane+`"}`)
		if !isErr || len(f.asked) != 0 {
			t.Fatalf("%s: want an error and no transcript read, got isErr=%v asked=%v %s", pane, isErr, f.asked, text)
		}
	}
	f.setSnap(withMeta(f.snap, "p-busy", "claude.session_id", "../../etc/passwd"))
	f.asked = nil
	if _, text, isErr := callTool(t, tools, "read_transcript", `{"pane":"builder"}`); !isErr || len(f.asked) != 0 {
		t.Fatalf("a non-uuid session id must never reach the reader: asked=%v %s", f.asked, text)
	}
}

func withMeta(s *domain.WorkspaceSnapshot, pane, k, v string) *domain.WorkspaceSnapshot {
	b, _ := json.Marshal(s)
	var cp domain.WorkspaceSnapshot
	_ = json.Unmarshal(b, &cp)
	for ti := range cp.Tabs {
		for p := range domain.PanesInTab(&cp.Tabs[ti]) {
			if p.ID == pane {
				if p.Meta == nil {
					p.Meta = map[string]string{}
				}
				p.Meta[k] = v
			}
		}
	}
	return &cp
}

// The live backend reads the real files: the transcript under
// $CLAUDE_CONFIG_DIR/projects/<any>/<sid>.jsonl, with tool output dropped, and
// the catalogue under <rysh-dir>/llms.
func TestLiveSessionTranscriptAndModelsReadTheRealFiles(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	sid := "0b6b5c1e-2f3a-4d5e-8f90-123456789abc"
	proj := filepath.Join(cfgDir, "projects", "-work")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	lines := `{"type":"user","uuid":"u1","timestamp":"2026-11-22T10:00:00Z","message":{"content":"build it"}}
{"type":"assistant","uuid":"a1","timestamp":"2026-11-22T10:00:01Z","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./..."}}]}}
{"type":"user","uuid":"u2","timestamp":"2026-11-22T10:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"TOOL-OUTPUT-NEVER-SHOWN"}]}}
{"type":"assistant","uuid":"a2","timestamp":"2026-11-22T10:00:03Z","message":{"content":[{"type":"text","text":"tests pass"}]}}
`
	if err := os.WriteFile(filepath.Join(proj, sid+".jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	ryshDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ryshDir, "llms", "anthropic"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ryshDir, "llms", "anthropic", "opus"), []byte("model: claude-opus-5-5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := liveSession{ryshDir: ryshDir}
	evs, err := s.Transcript(context.Background(), sid)
	if err != nil || len(evs) == 0 {
		t.Fatalf("transcript: %v %v", evs, err)
	}
	b, _ := json.Marshal(evs)
	if !strings.Contains(string(b), "tests pass") || !strings.Contains(string(b), "go test") || strings.Contains(string(b), "TOOL-OUTPUT-NEVER-SHOWN") {
		t.Fatalf("transcript events = %s", b)
	}
	if _, err := s.Transcript(context.Background(), "0b6b5c1e-0000-4000-8000-000000000000"); err == nil {
		t.Fatal("a session with no file must be an error")
	}
	ms, err := s.Models(context.Background())
	if err != nil || len(ms) != 1 || ms[0].Ref != "anthropic/opus" || ms[0].Model != "claude-opus-5-5" || !ms[0].Enabled {
		t.Fatalf("models = %+v %v", ms, err)
	}
}

// ARCH: an archived pane is gone from list_panes unless asked for, and is
// marked when it is listed.
func TestMCPServeListPanesHidesArchived(t *testing.T) {
	f := fixtureSession()
	f.setSnap(withMeta(f.snap, "p-quiet", "pane.archived", "2026-11-22T18:00:00Z"))
	tools := mcpserve.New(f, false)
	_, text, isErr := callTool(t, tools, "list_panes", `{}`)
	if isErr || strings.Contains(text, "p-quiet") || !strings.Contains(text, "p-busy") {
		t.Fatalf("list_panes must hide the archived pane: %s", text)
	}
	_, text, isErr = callTool(t, tools, "list_panes", `{"include_archived":true}`)
	if isErr || !strings.Contains(text, "p-quiet") || !strings.Contains(text, `"archived": true`) {
		t.Fatalf("include_archived must list and mark it: %s", text)
	}
}

// ARCH: archive_pane / unarchive_pane are write tools. Each passes the policy
// gate, then runs the pane's own ##pane archive / unarchive on that pane.
func TestMCPServeArchiveToolsAreGatedWrites(t *testing.T) {
	f := fixtureSession()
	tools := mcpserve.New(f, true)
	for _, c := range []struct{ tool, want string }{
		{"archive_pane", "p-busy|pane archive --pane p-busy --json"},
		{"unarchive_pane", "p-busy|pane unarchive --pane p-busy --json"},
	} {
		if _, text, isErr := callTool(t, tools, c.tool, `{"pane":"builder"}`); isErr {
			t.Fatalf("%s: %s", c.tool, text)
		}
		if got := f.commands[len(f.commands)-1]; got != c.want {
			t.Fatalf("%s ran %q, want %q", c.tool, got, c.want)
		}
		if g := f.gates[len(f.gates)-1]; g.Tool != c.tool {
			t.Fatalf("%s gated as %q", c.tool, g.Tool)
		}
	}
	f.gateResp = &msg.MsgCLIResponse{OK: false, Error: "policy: gated"}
	n := len(f.commands)
	if _, _, isErr := callTool(t, tools, "archive_pane", `{"pane":"builder"}`); !isErr || len(f.commands) != n {
		t.Fatal("a refused gate must stop the archive")
	}
	if _, text, isErr := callTool(t, mcpserve.New(f, false), "archive_pane", `{"pane":"builder"}`); !isErr || !strings.Contains(text, "--allow-write") {
		t.Fatalf("archive_pane on a read-only server: %s", text)
	}
}

// Design 120 B-3: the live backend is what makes `rysh mcp serve` offer the
// browser tools — and only when it runs in a pane ($RYSH_PANE bound).
func TestMCPServeLiveBackendOffersBrowserToolsOnlyWhenBound(t *testing.T) {
	has := func(specs []mcpserve.ToolSpec, name string) bool {
		for _, s := range specs {
			if s.Name == name {
				return true
			}
		}
		return false
	}
	if specs := mcpserve.New(liveSession{self: "p1"}, true).Specs(); !has(specs, "browser_read_text") || !has(specs, "browser_navigate") {
		t.Fatal("a pane-bound live server does not offer the browser tools")
	}
	if specs := mcpserve.New(liveSession{}, true).Specs(); has(specs, "browser_read_text") {
		t.Fatal("a live server bound to no pane offers browser tools")
	}
}

// `rysh mcp serve --http` offers no browser tools, even from inside a pane.
func TestMCPServeHTTPHasNoBrowserTools(t *testing.T) {
	has := func(specs []mcpserve.ToolSpec) bool {
		for _, s := range specs {
			if strings.HasPrefix(s.Name, "browser_") {
				return true
			}
		}
		return false
	}
	if !has(newMCPTools(liveSession{self: "p1"}, true, false).Specs()) {
		t.Fatal("stdio server in a pane lost its browser tools")
	}
	if has(newMCPTools(liveSession{self: "p1"}, true, true).Specs()) {
		t.Fatal("--http server in a pane offers browser tools")
	}
}
