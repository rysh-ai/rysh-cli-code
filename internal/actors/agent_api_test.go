// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/teamapprove"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

// SC-C3 daemon runner (out/surpass-c3-design.md 3c; security-lead ledger 439
// C3-3/C3-4/C3-5; cli-core review asks 1-6): a hosted agent API call reaches
// this daemon only with upstream.agent_api on; reads come back masked; a steer
// to a shell, or one the policy holds, waits for the owner's own approval and
// its input stays in memory only.

const apiFakeSecret = "sk-ant-api03-FAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE0123456789abcdef"

type fakeAgentTools struct {
	mu    sync.Mutex
	calls []string
	args  []json.RawMessage
	gate  AgentAPIGate
	out   map[string]string
}

func (f *fakeAgentTools) Call(ctx context.Context, name string, raw json.RawMessage) (string, bool) {
	f.mu.Lock()
	f.calls, f.args = append(f.calls, name), append(f.args, raw)
	f.mu.Unlock()
	if name == "send_input" || name == "start_pane" {
		resp, err := f.gate(ctx, &msg.MsgCLIMCPGate{Tool: name, Args: raw, Target: "p1", Caller: "mcp"})
		if err != nil || !resp.OK {
			return "refused: " + resp.Error, true
		}
		return `{"sent":true}`, false
	}
	if o, ok := f.out[name]; ok {
		return o, false
	}
	return `{}`, false
}

func (f *fakeAgentTools) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

type agentFixture struct {
	r       *agentAPIRunner
	tools   *fakeAgentTools
	mu      sync.Mutex
	posted  []agentAPIAnswer
	rids    []string
	selfs   []teamapprove.Request
	closed  []string
	audits  []MCPAuditEntry
	gateWhy string
	gateRul string
	panes   map[string]apiPaneState
	now     time.Time
}

func newAgentFixture(t *testing.T, level string) *agentFixture {
	t.Helper()
	f := &agentFixture{now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC),
		panes: map[string]apiPaneState{
			"p1": {ID: "p1", Program: "claude", PGID: 100},
			"sh": {ID: "sh", Program: "", PGID: 0},
		}}
	f.tools = &fakeAgentTools{out: map[string]string{
		"read_pane":  `{"pane":"p1","text":"key ` + apiFakeSecret + ` \x1b[31mred\x1b[0m\x07 bell \u009b csi"}`,
		"list_panes": `{"panes":[{"id":"p1"}]}`,
	}}
	f.r = newAgentAPIRunner(agentAPIDeps{
		Level:    level,
		DaemonID: "0123456789abcdef0123456789abcdef",
		Tools: func(g AgentAPIGate) AgentAPIToolSet {
			f.tools.gate = g
			return f.tools
		},
		Post: func(_ context.Context, rid string, a agentAPIAnswer) error {
			f.mu.Lock()
			f.posted, f.rids = append(f.posted, a), append(f.rids, rid)
			f.mu.Unlock()
			return nil
		},
		PostSelf: func(_ context.Context, r teamapprove.Request) error {
			f.mu.Lock()
			f.selfs = append(f.selfs, r)
			f.mu.Unlock()
			return nil
		},
		CloseApproval: func(_ context.Context, id, reason string) error {
			f.mu.Lock()
			f.closed = append(f.closed, id+":"+reason)
			f.mu.Unlock()
			return nil
		},
		GateCheck: func(*msg.MsgCLIMCPGate) (string, string) { return f.gateWhy, f.gateRul },
		Audit: func(e MCPAuditEntry) error {
			f.mu.Lock()
			f.audits = append(f.audits, e)
			f.mu.Unlock()
			return nil
		},
		Redact: func(s string) string { return tools.RedactSecrets(s, []string{apiFakeSecret}) },
		Pane: func(ref string) (apiPaneState, bool) {
			f.mu.Lock()
			defer f.mu.Unlock()
			p, ok := f.panes[ref]
			return p, ok
		},
		Now: func() time.Time { return f.now },
	})
	return f
}

func (f *agentFixture) call(id, tool, scope string, args string) {
	f.r.handle(context.Background(), agentAPIRequest{RequestID: id, UserID: "ada", ClientID: "c1", ClientName: "Claude",
		Scope: scope, Tool: tool, Args: json.RawMessage(args), ExpiresAt: f.now.Add(30 * time.Second)})
}

func (f *agentFixture) last(t *testing.T) agentAPIAnswer {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.posted) == 0 {
		t.Fatal("nothing answered")
	}
	return f.posted[len(f.posted)-1]
}

func TestAgentAPIReadIsMaskedStrippedAndCapped(t *testing.T) {
	f := newAgentFixture(t, "read")
	f.call("r1", "read_pane", "agents:read", `{"pane":"p1"}`)
	a := f.last(t)
	if !a.OK || a.Status != "done" {
		t.Fatalf("read answer %+v", a)
	}
	if strings.Contains(a.Text, apiFakeSecret) || strings.Contains(a.Text, "FAKEFAKE") {
		t.Fatal("a planted secret left the daemon")
	}
	for _, c := range []string{"\x1b", "\x07", "\u009b"} {
		if strings.Contains(a.Text, c) {
			t.Fatalf("control %q left in the answer", c)
		}
	}
	// A huge screen is cut with a marker, never failed.
	f.tools.out["read_pane"] = strings.Repeat("x", agentAPIMaxText*2)
	f.call("r2", "read_pane", "agents:read", `{"pane":"p1"}`)
	a = f.last(t)
	if !a.OK || len(a.Text) > agentAPIMaxText+200 || !strings.Contains(a.Text, "[truncated by rysh]") {
		t.Fatalf("oversized read: ok=%v len=%d", a.OK, len(a.Text))
	}
	// wait_for_pane_state is capped at 60 s.
	f.call("r3", "wait_for_pane_state", "agents:read", `{"pane":"p1","state":"idle","timeout_seconds":600}`)
	var w map[string]any
	_ = json.Unmarshal(f.tools.args[len(f.tools.args)-1], &w)
	if w["timeout_seconds"].(float64) > 60 {
		t.Fatalf("wait not capped: %v", w)
	}
}

func TestAgentAPIDedupeExpiryAndRate(t *testing.T) {
	f := newAgentFixture(t, "read")
	f.call("d1", "list_panes", "agents:read", `{}`)
	f.call("d1", "list_panes", "agents:read", `{}`)
	if n := len(f.tools.called()); n != 1 {
		t.Fatalf("a re-delivered request ran %d times", n)
	}
	// An expired request is dropped unanswered.
	f.r.handle(context.Background(), agentAPIRequest{RequestID: "old", UserID: "ada", Scope: "agents:read", Tool: "list_panes",
		ExpiresAt: f.now.Add(-time.Second)})
	if len(f.posted) != 1 {
		t.Fatalf("expired request answered: %d posts", len(f.posted))
	}
	// The dedupe cache forgets after its window, and stays bounded.
	f.now = f.now.Add(agentAPISeenTTL + time.Second)
	f.call("d1", "list_panes", "agents:read", `{}`)
	if n := len(f.tools.called()); n != 2 {
		t.Fatalf("after the window the id should be new again: %d calls", n)
	}
	for i := 0; i < agentAPISeenMax+50; i++ {
		f.r.first("x"+string(rune('a'+i%26))+time.Duration(i).String(), f.now)
	}
	if n := f.r.seenCount(); n > agentAPISeenMax {
		t.Fatalf("dedupe cache grew to %d (max %d)", n, agentAPISeenMax)
	}
	// Daemon-side read limit: past it, an error answer and no tool call.
	f2 := newAgentFixture(t, "read")
	for i := 0; i < agentAPIReadsPerMin+5; i++ {
		f2.call("rl"+time.Duration(i).String(), "list_panes", "agents:read", `{}`)
	}
	if n := len(f2.tools.called()); n != agentAPIReadsPerMin {
		t.Fatalf("rate limit: %d calls ran, want %d", n, agentAPIReadsPerMin)
	}
	if a := f2.last(t); a.OK || !strings.Contains(a.Text, "too many") {
		t.Fatalf("over the limit: %+v", a)
	}
}

func TestAgentAPIReadLevelNeverSteers(t *testing.T) {
	f := newAgentFixture(t, "read")
	f.call("s1", "send_input", "agents:steer", `{"pane":"p1","input":"hi","mode":"prompt"}`)
	if a := f.last(t); a.OK || a.Status != "refused" || !strings.Contains(a.Text, "read") {
		t.Fatalf("steer on a read daemon: %+v", a)
	}
	f2 := newAgentFixture(t, "steer")
	f2.call("s2", "start_pane", "agents:read", `{"kind":"claude"}`)
	if a := f2.last(t); a.OK || a.Status != "refused" {
		t.Fatalf("steer with a read token: %+v", a)
	}
	if len(f.tools.called())+len(f2.tools.called()) != 0 {
		t.Fatal("a refused steer reached the tools")
	}
	for _, unknown := range []string{"merge_approve", "channel_send", "board_post"} {
		f2.call("u-"+unknown, unknown, "agents:steer", `{}`)
		if a := f2.last(t); a.OK {
			t.Fatalf("%s ran", unknown)
		}
	}
}

func TestAgentAPISteerToAgentRunsGatedAsAPI(t *testing.T) {
	f := newAgentFixture(t, "steer")
	f.call("g1", "send_input", "agents:steer", `{"pane":"p1","input":"please run the tests","mode":"prompt"}`)
	if a := f.last(t); !a.OK || a.Status != "done" {
		t.Fatalf("allowed steer: %+v", a)
	}
	if len(f.audits) != 1 || f.audits[0].Caller != "api:Claude" || f.audits[0].Status != "allowed" {
		t.Fatalf("audit %+v", f.audits)
	}
	// Policy hard block: refused at once, no approval offered.
	f.gateWhy, f.gateRul = "governed execution is blocked: x", "policy.blocked"
	f.call("g2", "send_input", "agents:steer", `{"pane":"p1","input":"go","mode":"prompt"}`)
	if a := f.last(t); a.Status != "refused" || len(f.selfs) != 0 {
		t.Fatalf("hard block: %+v selfs=%d", a, len(f.selfs))
	}
}

func TestAgentAPIShellAndGatedWaitForOwnerApproval(t *testing.T) {
	f := newAgentFixture(t, "steer")
	secretInput := "rm -rf build && echo TOPSECRETINPUT"
	f.call("a1", "send_input", "agents:steer", `{"pane":"p1","input":"`+secretInput+`","mode":"shell"}`)
	a := f.last(t)
	if a.Status != "pending_approval" || a.ActionID == "" || len(f.tools.called()) != 0 {
		t.Fatalf("shell input: %+v calls=%v", a, f.tools.called())
	}
	if len(f.selfs) != 1 || f.selfs[0].RemoteApprove == nil || !*f.selfs[0].RemoteApprove || f.selfs[0].RequestID != a.ActionID ||
		f.selfs[0].Kind != "tool" {
		t.Fatalf("self approval record %+v", f.selfs)
	}
	rec, _ := json.Marshal(f.selfs[0])
	if strings.Contains(string(rec), "TOPSECRETINPUT") || strings.Contains(a.Text, "TOPSECRETINPUT") {
		t.Fatal("the input text left the daemon in the approval record or the answer")
	}
	// Another member's answer, and a garbled one, change nothing.
	f.r.answer(teamapprove.Answer{RequestID: a.ActionID, Decision: "approve", ApproverID: "bob"})
	f.r.answer(teamapprove.Answer{RequestID: "nope", Decision: "approve", ApproverID: "ada"})
	if len(f.tools.called()) != 0 {
		t.Fatal("ran on another member's approval")
	}
	// The owner approves: the pane is the same, it runs, audited as approved, input gone from memory.
	f.r.answer(teamapprove.Answer{RequestID: a.ActionID, Decision: "approve", ApproverID: "ada"})
	if c := f.tools.called(); len(c) != 1 || c[0] != "send_input" {
		t.Fatalf("after approve: %v", c)
	}
	last := f.audits[len(f.audits)-1]
	if last.Status != "approved" || last.Caller != "api:Claude" {
		t.Fatalf("approved audit %+v", last)
	}
	for _, e := range f.audits {
		b, _ := json.Marshal(e)
		if strings.Contains(string(b), "TOPSECRETINPUT") {
			t.Fatal("input text in the audit")
		}
	}
	if f.r.heldInput(a.ActionID) {
		t.Fatal("the input is still held after it ran")
	}
	f.call("a1-get", "get_action", "agents:read", `{"action_id":"`+a.ActionID+`"}`)
	if g := f.last(t); !g.OK || !strings.Contains(g.Text, `"done"`) {
		t.Fatalf("get_action: %+v", g)
	}
	// Another user cannot read the action.
	f.r.handle(context.Background(), agentAPIRequest{RequestID: "a1-bob", UserID: "bob", ClientName: "X", Scope: "agents:read",
		Tool: "get_action", Args: json.RawMessage(`{"action_id":"` + a.ActionID + `"}`), ExpiresAt: f.now.Add(time.Minute)})
	if g := f.last(t); g.OK {
		t.Fatalf("another user's get_action: %+v", g)
	}
}

func TestAgentAPIApprovalDenyTimeoutAndChangedPane(t *testing.T) {
	f := newAgentFixture(t, "steer")
	// Prompt to a plain shell pane is input to a shell: approval (C3-3).
	f.call("b1", "send_input", "agents:steer", `{"pane":"sh","input":"ls","mode":"prompt"}`)
	deny := f.last(t)
	if deny.Status != "pending_approval" {
		t.Fatalf("prompt into a shell pane: %+v", deny)
	}
	f.r.answer(teamapprove.Answer{RequestID: deny.ActionID, Decision: "deny", ApproverID: "ada"})
	if len(f.tools.called()) != 0 || f.r.heldInput(deny.ActionID) {
		t.Fatal("denied input ran or is still held")
	}
	// Policy-gated prompt to an agent: approval; the pane's program restarts before the answer: refused.
	f.gateWhy, f.gateRul = "mcp_send_input requires approval by always_gate", "approval.always_gate"
	f.call("b2", "send_input", "agents:steer", `{"pane":"p1","input":"deploy","mode":"prompt"}`)
	moved := f.last(t)
	if moved.Status != "pending_approval" {
		t.Fatalf("gated prompt: %+v", moved)
	}
	f.mu.Lock()
	f.panes["p1"] = apiPaneState{ID: "p1", Program: "bash", PGID: 222}
	f.mu.Unlock()
	f.r.answer(teamapprove.Answer{RequestID: moved.ActionID, Decision: "approve", ApproverID: "ada"})
	if len(f.tools.called()) != 0 {
		t.Fatal("typed into a pane that changed after the approval was asked")
	}
	f.call("b2-get", "get_action", "agents:read", `{"action_id":"`+moved.ActionID+`"}`)
	if g := f.last(t); !strings.Contains(g.Text, `"refused"`) {
		t.Fatalf("changed pane action: %+v", g)
	}
	// start_pane kind shell: approval; its prompt never in the record. Then nobody answers for 5 minutes.
	f.call("b3", "start_pane", "agents:steer", `{"kind":"shell"}`)
	timeout := f.last(t)
	if timeout.Status != "pending_approval" {
		t.Fatalf("start shell: %+v", timeout)
	}
	f.now = f.now.Add(teamapprove.GateTimeout + time.Second)
	f.r.sweep(context.Background())
	if f.r.heldInput(timeout.ActionID) || len(f.closed) == 0 || !strings.HasPrefix(f.closed[len(f.closed)-1], timeout.ActionID+":") {
		t.Fatalf("timeout: held=%v closed=%v", f.r.heldInput(timeout.ActionID), f.closed)
	}
	f.r.answer(teamapprove.Answer{RequestID: timeout.ActionID, Decision: "approve", ApproverID: "ada"})
	if len(f.tools.called()) != 0 {
		t.Fatal("ran after the approval window closed")
	}
	// A claude pane with a first prompt: allowed by policy here, runs at once; the prompt never in the audit.
	f.gateWhy, f.gateRul = "", ""
	f.call("b4", "start_pane", "agents:steer", `{"kind":"claude","prompt":"SECRETPROMPT fix the bug"}`)
	if a := f.last(t); a.Status != "done" {
		t.Fatalf("start claude: %+v", a)
	}
	for _, e := range f.audits {
		b, _ := json.Marshal(e)
		if strings.Contains(string(b), "SECRETPROMPT") {
			t.Fatal("start_pane prompt in the audit")
		}
	}
}

// The gate itself: a write the policy holds is refused unless the owner
// approved it, even if the policy changed after the runner's own check; an
// approved one still stops at a blocked session; a write that cannot be
// audited does not run.
func TestAgentAPIGateDecides(t *testing.T) {
	f := newAgentFixture(t, "steer")
	ctx := context.WithValue(context.Background(), agentCallKey{}, agentCall{client: "Claude"})
	f.gateWhy, f.gateRul = "mcp_send_input requires approval by always_gate", "approval.always_gate"
	if resp, _ := f.r.gate(ctx, &msg.MsgCLIMCPGate{Tool: "send_input", Target: "p1"}); resp.OK {
		t.Fatal("a held write passed the gate without an approval")
	}
	approved := context.WithValue(context.Background(), agentCallKey{}, agentCall{client: "Claude", approval: "a1"})
	if resp, _ := f.r.gate(approved, &msg.MsgCLIMCPGate{Tool: "send_input", Target: "p1"}); !resp.OK {
		t.Fatalf("an approved write was refused: %+v", resp)
	}
	f.gateWhy, f.gateRul = "governed execution is blocked: x", "policy.blocked"
	if resp, _ := f.r.gate(approved, &msg.MsgCLIMCPGate{Tool: "send_input", Target: "p1"}); resp.OK {
		t.Fatal("an approval got past a blocked session")
	}
	f.gateWhy, f.gateRul = "", ""
	f.r.d.Audit = func(MCPAuditEntry) error { return errors.New("disk full") }
	if resp, _ := f.r.gate(ctx, &msg.MsgCLIMCPGate{Tool: "send_input", Target: "p1"}); resp.OK {
		t.Fatal("an unaudited write passed the gate")
	}
}

// When the approval cannot be sent, nothing is typed and the input is not kept.
func TestAgentAPIApprovalPostFailureDropsInput(t *testing.T) {
	f := newAgentFixture(t, "steer")
	f.r.d.PostSelf = func(context.Context, teamapprove.Request) error { return errors.New("server down") }
	f.call("e1", "send_input", "agents:steer", `{"pane":"p1","input":"ls","mode":"shell"}`)
	a := f.last(t)
	if a.Status != "refused" || len(f.tools.called()) != 0 {
		t.Fatalf("post failure: %+v", a)
	}
	f.r.mu.Lock()
	defer f.r.mu.Unlock()
	for id, act := range f.r.actions {
		if act.args != nil {
			t.Fatalf("action %s kept its input after the approval could not be sent", id)
		}
	}
}

// The runner strips ESC/C0/C1 itself, whatever the masking does.
func TestAgentAPICleanStripsControlsItself(t *testing.T) {
	f := newAgentFixture(t, "read")
	f.r.d.Redact = func(s string) string { return s }
	got := f.r.clean("a\x1b[31mb\x07c\u009bd\x00e\nf\tg")
	if got != "abcde\nf\tg" {
		t.Fatalf("clean = %q", got)
	}
}

// cli-core review fix 1: a secret split by an escape sequence is still masked:
// escape sequences go first, then controls, and the secret redaction runs last.
func TestAgentAPISecretSplitByEscapeIsMasked(t *testing.T) {
	f := newAgentFixture(t, "read")
	// A masker that knows values only (it does not strip escapes itself), so the
	// order inside clean() is what this test checks.
	f.r.d.Redact = func(s string) string { return strings.ReplaceAll(s, apiFakeSecret, "[secret]") }
	split := apiFakeSecret[:6] + "\x1b[0m" + apiFakeSecret[6:]
	got := f.r.clean("key " + split + " end")
	if strings.Contains(got, apiFakeSecret) || strings.Contains(got, apiFakeSecret[6:]) || strings.Contains(got, "\x1b") ||
		!strings.Contains(got, "[secret]") {
		// Never print the text: it holds a key-shaped value.
		t.Fatalf("a secret split by an SGR sequence left the daemon (whole=%v tail=%v esc=%v masked=%v)",
			strings.Contains(got, apiFakeSecret), strings.Contains(got, apiFakeSecret[6:]), strings.Contains(got, "\x1b"), strings.Contains(got, "[secret]"))
	}
}

// C3-ON verb parity: list_models is a read. A read token on a read-only
// machine runs it, and its text is masked and stripped like every read.
// read_transcript is not on the hosted agent API in 0.2.22 (security-lead
// ledger 573 RT-2: it would send whole conversations out through rysh.ai):
// it is refused as an unknown tool and runs nothing.
func TestAgentAPIParityReadsAreReadLevelAndMasked(t *testing.T) {
	f := newAgentFixture(t, "read")
	f.tools.out["list_models"] = `{"models":[{"ref":"anthropic/opus ` + apiFakeSecret + "\x1b[31m red\x1b[0m" + `"}]}`
	f.call("pra", "list_models", "agents:read", `{}`)
	a := f.last(t)
	if !a.OK || a.Status != "done" {
		t.Fatalf("list_models on a read daemon with a read token: %+v", a)
	}
	if strings.Contains(a.Text, apiFakeSecret) || strings.Contains(a.Text, "\x1b") {
		t.Fatalf("list_models answer not masked/stripped")
	}
	f.tools.out["read_transcript"] = `{"events":[]}`
	f.call("prb", "read_transcript", "agents:read", `{"pane":"p1"}`)
	a = f.last(t)
	if a.Status != "error" || !strings.Contains(a.Text, `unknown tool "read_transcript"`) {
		t.Fatalf("read_transcript on the hosted agent API: %+v, want an unknown-tool refusal", a)
	}
	if AgentAPIAnswers("read_transcript") {
		t.Fatal("AgentAPIAnswers says the hosted agent API answers read_transcript")
	}
	if n := len(f.tools.called()); n != 1 {
		t.Fatalf("parity calls ran %d tools, want 1 (list_models only)", n)
	}
}
