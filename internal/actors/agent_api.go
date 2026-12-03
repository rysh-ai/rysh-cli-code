// SPDX-License-Identifier: Apache-2.0

package actors

// agent_api.go — SC-C3 (out/surpass-c3-design.md 3c; security-lead GO ledger
// 439 C3-3/C3-4/C3-5; cli-core review asks 1-6): the daemon side of the hosted
// agent API. With upstream.agent_api on, the daemon subscribes to its own
// server-only subject ws.<ws>.agent_api.<daemon_id> (readable only with this
// daemon's key), runs each call through the same tools as `rysh mcp serve`
// (internal/mcpserve, handed in by cmd/rysh: actors cannot import it), and
// posts the answer back to the server with its own key. Nothing goes back
// over NATS.
//
//   - "read" allows list_panes, read_pane, wait_for_pane_state and
//     get_action; "steer" adds send_input and start_pane. Read never implies
//     steer, and a steer also needs the token's agents:steer scope.
//   - Every answer is masked by the session's secret redaction, stripped of
//     ESC/C0/C1 controls and capped (truncated with a marker, never failed).
//   - Input to a shell (send_input in shell mode, or into a pane with no agent
//     in front, and start_pane kind shell) ALWAYS waits for the owner's own
//     approval (C3-3); so does a write the policy gates. A policy that failed
//     to load or a blocked session refuses outright. The approval is an
//     audience-self record (SC-C5b A2) only the token's user can answer on
//     rysh.ai (C3-4). The held input stays in this process's memory only:
//     never in the approval record, the audit or a log; it is dropped on
//     deny, timeout or once it ran. On approve the pane must still be the
//     same pane running the same program, else the write is refused.
//   - Request ids are deduped in a bounded cache with expiry, and reads and
//     steers are rate limited here too, behind the server's limits.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/rysh-ai/rysh-cli-code/internal/meeting"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/teamapprove"
)

// AgentAPIGate answers a write's policy gate (the shape of mcpserve's Backend.Gate).
type AgentAPIGate func(ctx context.Context, req *msg.MsgCLIMCPGate) (*msg.MsgCLIResponse, error)

// AgentAPIToolSet runs one tool (mcpserve.Tools in use).
type AgentAPIToolSet interface {
	Call(ctx context.Context, name string, raw json.RawMessage) (string, bool)
}

var (
	agentAPIToolsMu sync.Mutex
	agentAPITools   func(gate AgentAPIGate) AgentAPIToolSet
)

// SetAgentAPITools hands the daemon the tool set (cmd/rysh: mcpserve.Tools
// over the live session, with writes asking gate). Without it the hosted
// agent API stays off.
func SetAgentAPITools(f func(gate AgentAPIGate) AgentAPIToolSet) {
	agentAPIToolsMu.Lock()
	agentAPITools = f
	agentAPIToolsMu.Unlock()
}

func agentAPIToolsFactory() func(gate AgentAPIGate) AgentAPIToolSet {
	agentAPIToolsMu.Lock()
	defer agentAPIToolsMu.Unlock()
	return agentAPITools
}

const (
	agentAPISeenTTL      = 70 * time.Second // the server's longest window
	agentAPISeenMax      = 4096
	agentAPIMaxText      = 200 << 10 // under the server's 256 KiB answer cap
	agentAPIReadsPerMin  = 150       // the server allows 120 per token
	agentAPISteersPerMin = 40        // the server allows 30 per token
	agentAPIWaitMax      = 60        // seconds
	agentAPIMaxActions   = 64
)

// agentAPITools is every tool this daemon answers, with the level it needs.
// read_transcript is not one in 0.2.22: it would send whole conversations
// out through rysh.ai (security-lead ledger 573 RT-2).
var agentAPIToolLevel = map[string]string{
	"list_panes": "read", "read_pane": "read", "wait_for_pane_state": "read", "get_action": "read",
	"list_models": "read",
	"send_input":  "steer", "start_pane": "steer",
}

// AgentAPIAnswers reports whether the hosted agent API answers tool. Its
// callers are outside the session, so search_chats is never one (E7-SRCH SR-2).
func AgentAPIAnswers(tool string) bool {
	_, ok := agentAPIToolLevel[tool]
	return ok
}

// agentCLIPrograms are the foreground programs that take a prompt, not a
// shell line. Any other program, or none, is treated as a shell (C3-3).
var agentCLIPrograms = map[string]bool{"claude": true, "codex": true, "opencode": true, "cursor-agent": true, "gemini": true}

// agentAPIRequest is what the server publishes (rysh-server service.AgentRelayRequest).
type agentAPIRequest struct {
	RequestID  string          `json:"request_id"`
	UserID     string          `json:"user_id"`
	ClientID   string          `json:"client_id"`
	ClientName string          `json:"client_name"`
	Scope      string          `json:"scope"`
	Tool       string          `json:"tool"`
	Args       json.RawMessage `json:"args"`
	ExpiresAt  time.Time       `json:"expires_at"`
}

// agentAPIAnswer is what the daemon posts back.
type agentAPIAnswer struct {
	OK       bool   `json:"ok"`
	Status   string `json:"status"` // done | pending_approval | refused | error
	ActionID string `json:"action_id,omitempty"`
	Text     string `json:"text"`
}

// apiPaneState is what a pane is now: its id and the program in front.
type apiPaneState struct {
	ID      string
	Program string
	PGID    int
}

func (p apiPaneState) shell() bool { return !agentCLIPrograms[p.Program] }

// agentAPIDeps is everything the runner needs; the actor wires the real ones.
type agentAPIDeps struct {
	Level         string // read | steer
	DaemonID      string
	Tools         func(gate AgentAPIGate) AgentAPIToolSet
	Post          func(ctx context.Context, requestID string, a agentAPIAnswer) error
	PostSelf      func(ctx context.Context, r teamapprove.Request) error
	CloseApproval func(ctx context.Context, id, reason string) error
	GateCheck     func(m *msg.MsgCLIMCPGate) (reason, rule string)
	Audit         func(e MCPAuditEntry) error
	Redact        func(string) string
	Pane          func(ref string) (apiPaneState, bool)
	Now           func() time.Time
}

// agentAction is a steer waiting for (or done after) the owner's approval.
type agentAction struct {
	id, userID, client, tool, target string
	args                             json.RawMessage // memory only; nil once it ran, was denied or expired
	pane                             apiPaneState
	hasPane                          bool
	expires                          time.Time
	status                           string // pending_approval | done | refused | error
	text                             string
}

type agentCallKey struct{}

// agentCall is what the gate needs to know about the call in flight.
type agentCall struct {
	client   string
	approval string // the approved action id, or ""
}

type agentAPIRunner struct {
	d     agentAPIDeps
	tools AgentAPIToolSet

	mu      sync.Mutex
	seen    map[string]time.Time
	ring    []string
	actions map[string]*agentAction
	reads   []time.Time
	steers  []time.Time
}

func newAgentAPIRunner(d agentAPIDeps) *agentAPIRunner {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Redact == nil {
		d.Redact = func(string) string { return "" } // no redaction known: show nothing
	}
	r := &agentAPIRunner{d: d, seen: map[string]time.Time{}, actions: map[string]*agentAction{}}
	r.tools = d.Tools(r.gate)
	return r
}

// first reports whether requestID is new, remembering it for agentAPISeenTTL
// in a cache of at most agentAPISeenMax ids.
func (r *agentAPIRunner) first(requestID string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for len(r.ring) > 0 {
		head := r.ring[0]
		if t, ok := r.seen[head]; ok && now.Sub(t) < agentAPISeenTTL && len(r.ring) < agentAPISeenMax {
			break
		}
		delete(r.seen, head)
		r.ring = r.ring[1:]
	}
	if t, ok := r.seen[requestID]; ok && now.Sub(t) < agentAPISeenTTL {
		return false
	}
	if _, ok := r.seen[requestID]; !ok {
		r.ring = append(r.ring, requestID)
	}
	r.seen[requestID] = now
	return true
}

func (r *agentAPIRunner) seenCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.seen)
}

// allow is the daemon's own sliding-minute limit.
func (r *agentAPIRunner) allow(steer bool, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	list, max := &r.reads, agentAPIReadsPerMin
	if steer {
		list, max = &r.steers, agentAPISteersPerMin
	}
	kept := (*list)[:0]
	for _, t := range *list {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	*list = kept
	if len(*list) >= max {
		return false
	}
	*list = append(*list, now)
	return true
}

// clean drops escape sequences, then ESC/C0/C1 controls (newline and tab
// stay), masks secrets LAST so a secret split by an escape is whole again when
// it is masked (cli-core review fix 1, as SC-C5b B1), and caps the text.
func (r *agentAPIRunner) clean(s string) string {
	s = StripANSI(s)
	var b strings.Builder
	for _, c := range s {
		if c == '\n' || c == '\t' || !(unicode.IsControl(c) || (c >= 0x80 && c <= 0x9f)) {
			b.WriteRune(c)
		}
	}
	out := r.d.Redact(b.String())
	if len(out) > agentAPIMaxText {
		cut := agentAPIMaxText
		for cut > 0 && !utf8RuneStart(out[cut]) {
			cut--
		}
		out = out[:cut] + "\n[truncated by rysh]"
	}
	return out
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

func (r *agentAPIRunner) post(ctx context.Context, req agentAPIRequest, a agentAPIAnswer) {
	a.Text = r.clean(a.Text)
	_ = r.d.Post(ctx, req.RequestID, a)
}

func refusedAnswer(text string) agentAPIAnswer {
	return agentAPIAnswer{OK: false, Status: "refused", Text: text}
}

// handle runs one call from the server.
func (r *agentAPIRunner) handle(ctx context.Context, req agentAPIRequest) {
	now := r.d.Now()
	if req.RequestID == "" || !now.Before(req.ExpiresAt) || !r.first(req.RequestID, now) {
		return
	}
	level, known := agentAPIToolLevel[req.Tool]
	if !known {
		r.post(ctx, req, agentAPIAnswer{Status: "error", Text: fmt.Sprintf("unknown tool %q", req.Tool)})
		return
	}
	steer := level == "steer"
	if steer && r.d.Level != "steer" {
		r.post(ctx, req, refusedAnswer("this machine allows reads only (upstream.agent_api: read)"))
		return
	}
	if steer && req.Scope != "agents:steer" {
		r.post(ctx, req, refusedAnswer("this app may only read (scope agents:read)"))
		return
	}
	if !r.allow(steer, now) {
		r.post(ctx, req, agentAPIAnswer{Status: "error", Text: "too many calls to this machine; try again in a minute"})
		return
	}
	switch req.Tool {
	case "get_action":
		r.post(ctx, req, r.getAction(req))
	case "send_input", "start_pane":
		r.post(ctx, req, r.steer(ctx, req, now))
	default:
		args := req.Args
		if req.Tool == "wait_for_pane_state" {
			args = capWait(args)
		}
		text, isErr := r.tools.Call(ctx, req.Tool, args)
		r.post(ctx, req, toolAnswer(text, isErr))
	}
}

func toolAnswer(text string, isErr bool) agentAPIAnswer {
	if isErr {
		if strings.HasPrefix(text, "policy:") {
			return refusedAnswer(text)
		}
		return agentAPIAnswer{Status: "error", Text: text}
	}
	return agentAPIAnswer{OK: true, Status: "done", Text: text}
}

func capWait(raw json.RawMessage) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	if v, ok := m["timeout_seconds"].(float64); !ok || v > agentAPIWaitMax {
		m["timeout_seconds"] = agentAPIWaitMax
	}
	out, _ := json.Marshal(m)
	return out
}

type steerArgs struct {
	Pane     string `json:"pane"`
	Mode     string `json:"mode"`
	Kind     string `json:"kind"`
	NearPane string `json:"near_pane"`
}

// steer runs a write now, or holds it for the owner's approval.
func (r *agentAPIRunner) steer(ctx context.Context, req agentAPIRequest, now time.Time) agentAPIAnswer {
	var a steerArgs
	if json.Unmarshal(req.Args, &a) != nil {
		return agentAPIAnswer{Status: "error", Text: "invalid arguments"}
	}
	ref := a.Pane
	if req.Tool == "start_pane" {
		ref = a.NearPane
	}
	var pane apiPaneState
	hasPane := false
	if ref != "" {
		p, ok := r.d.Pane(ref)
		if !ok {
			return agentAPIAnswer{Status: "error", Text: "no such pane"}
		}
		pane, hasPane = p, true
	}
	// C3-3: input to a shell always waits for the owner.
	shell := (req.Tool == "send_input" && (a.Mode == "" || a.Mode == "shell" || pane.shell())) ||
		(req.Tool == "start_pane" && a.Kind == "shell")
	reason, rule := r.d.GateCheck(&msg.MsgCLIMCPGate{Tool: req.Tool, Args: req.Args, Target: pane.ID, Caller: "api:" + req.ClientName})
	if rule == "policy.load" || rule == "policy.blocked" {
		r.audit(req.ClientName, req.Tool, pane.ID, "refused", rule, reason)
		return refusedAnswer("policy: " + reason)
	}
	if !shell && reason == "" {
		text, isErr := r.tools.Call(context.WithValue(ctx, agentCallKey{}, agentCall{client: req.ClientName}), req.Tool, req.Args)
		return toolAnswer(text, isErr)
	}
	return r.hold(ctx, req, pane, hasPane, now)
}

func newActionID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// hold opens the owner's own approval and keeps the input in memory.
func (r *agentAPIRunner) hold(ctx context.Context, req agentAPIRequest, pane apiPaneState, hasPane bool, now time.Time) agentAPIAnswer {
	act := &agentAction{id: newActionID(), userID: req.UserID, client: req.ClientName, tool: req.Tool, target: pane.ID,
		args: append(json.RawMessage(nil), req.Args...), pane: pane, hasPane: hasPane,
		expires: now.Add(teamapprove.GateTimeout), status: "pending_approval"}
	r.mu.Lock()
	open := 0
	for _, x := range r.actions {
		if x.status == "pending_approval" {
			open++
		}
	}
	if open >= agentAPIMaxActions {
		r.mu.Unlock()
		return agentAPIAnswer{Status: "error", Text: "too many steers are waiting for your approval on this machine"}
	}
	r.actions[act.id] = act
	r.mu.Unlock()
	allow := true
	name := pane.ID
	if name == "" {
		name = "new pane"
	}
	summary := fmt.Sprintf("%s from %q through the rysh API", req.Tool, clipRunes(req.ClientName, 40))
	if req.Tool == "start_pane" {
		var a steerArgs
		_ = json.Unmarshal(req.Args, &a)
		summary = fmt.Sprintf("start a %s pane from %q through the rysh API", a.Kind, clipRunes(req.ClientName, 40))
	}
	err := r.d.PostSelf(ctx, teamapprove.Request{RequestID: act.id, DaemonID: r.d.DaemonID, PaneID: name, PaneName: name,
		Kind: "tool", Summary: summary, ExpiresAt: act.expires, RemoteApprove: &allow})
	r.audit(req.ClientName, req.Tool, pane.ID, "held", "approval", "waiting for the owner's approval on rysh.ai")
	if err != nil {
		r.finish(act.id, "refused", "the approval could not be sent to rysh.ai; nothing was typed")
		return refusedAnswer("the approval could not be sent to rysh.ai; nothing was typed")
	}
	return agentAPIAnswer{OK: false, Status: "pending_approval", ActionID: act.id,
		Text: "waiting for your approval on rysh.ai (5 minutes); then call get_action"}
}

// finish records an action's outcome and drops its input.
func (r *agentAPIRunner) finish(id, status, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a, ok := r.actions[id]; ok {
		a.status, a.text, a.args = status, text, nil
	}
}

// heldInput reports whether an action still holds its input (tests).
func (r *agentAPIRunner) heldInput(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.actions[id]
	return ok && a.args != nil
}

// answer applies the owner's answer from the daemon's answer subject.
func (r *agentAPIRunner) answer(ans teamapprove.Answer) {
	r.mu.Lock()
	act, ok := r.actions[ans.RequestID]
	if !ok || act.status != "pending_approval" || act.userID == "" || ans.ApproverID != act.userID || !r.d.Now().Before(act.expires) {
		r.mu.Unlock()
		return
	}
	args := act.args
	act.args = nil
	r.mu.Unlock()
	if ans.Decision != "approve" {
		r.audit(act.client, act.tool, act.target, "refused", "approval", "denied by the owner")
		r.finish(act.id, "refused", "denied by the owner; nothing was typed")
		return
	}
	if act.hasPane {
		now, ok := r.d.Pane(act.pane.ID)
		if !ok || now != act.pane {
			r.audit(act.client, act.tool, act.target, "refused", "approval", "the pane changed after the approval was asked")
			r.finish(act.id, "refused", "the pane changed after the approval was asked; nothing was typed")
			return
		}
	}
	ctx := context.WithValue(context.Background(), agentCallKey{}, agentCall{client: act.client, approval: act.id})
	text, isErr := r.tools.Call(ctx, act.tool, args)
	a := toolAnswer(text, isErr)
	r.finish(act.id, a.Status, r.clean(a.Text))
}

// sweep refuses actions whose approval window passed and forgets old ones.
func (r *agentAPIRunner) sweep(ctx context.Context) {
	now := r.d.Now()
	var expired []string
	r.mu.Lock()
	for id, a := range r.actions {
		switch {
		case a.status == "pending_approval" && !now.Before(a.expires):
			a.status, a.text, a.args = "refused", "nobody approved it in time; nothing was typed", nil
			expired = append(expired, id)
		case a.status != "pending_approval" && now.Sub(a.expires) > time.Hour:
			delete(r.actions, id)
		}
	}
	r.mu.Unlock()
	for _, id := range expired {
		_ = r.d.CloseApproval(ctx, id, "expired")
	}
}

func (r *agentAPIRunner) getAction(req agentAPIRequest) agentAPIAnswer {
	var a struct {
		ActionID string `json:"action_id"`
	}
	_ = json.Unmarshal(req.Args, &a)
	r.mu.Lock()
	act, ok := r.actions[a.ActionID]
	var status, text string
	if ok && act.userID == req.UserID {
		status, text = act.status, act.text
	}
	r.mu.Unlock()
	if status == "" {
		return agentAPIAnswer{Status: "error", Text: "no such action"}
	}
	b, _ := json.Marshal(map[string]string{"action_id": a.ActionID, "status": status, "result": text})
	return agentAPIAnswer{OK: true, Status: "done", Text: string(b)}
}

func (r *agentAPIRunner) audit(client, tool, target, status, rule, reason string) {
	_ = r.d.Audit(MCPAuditEntry{Time: r.d.Now().UTC(), Caller: clipRunes("api:"+client, 40), Tool: clipRunes(tool, 80),
		Target: clipRunes(meeting.Redact(target), 160), Status: status, Rule: rule, Reason: clipRunes(reason, 240)})
}

// gate is the tool set's policy gate for API calls: the caller is "api:<app>";
// an approved action skips the approval rule but never a failed policy load or
// a blocked session; every attempt is audited, and a write that cannot be
// audited does not run.
func (r *agentAPIRunner) gate(ctx context.Context, req *msg.MsgCLIMCPGate) (*msg.MsgCLIResponse, error) {
	call, _ := ctx.Value(agentCallKey{}).(agentCall)
	req.Caller = "api:" + call.client
	reason, rule := r.d.GateCheck(req)
	hard := rule == "policy.load" || rule == "policy.blocked"
	status, why := "allowed", ""
	switch {
	case hard, reason != "" && call.approval == "":
		status, why = "refused", reason
	case call.approval != "":
		status, rule, why = "approved", "approval:"+call.approval, "approved by the owner on rysh.ai"
	}
	entry := MCPAuditEntry{Time: r.d.Now().UTC(), Caller: clipRunes(req.Caller, 40), Tool: clipRunes(req.Tool, 80),
		Target: clipRunes(meeting.Redact(req.Target), 160), Status: status, Rule: rule, Reason: clipRunes(why, 240)}
	if err := r.d.Audit(entry); err != nil {
		return &msg.MsgCLIResponse{OK: false, Error: "mcp audit log unavailable: " + err.Error()}, nil
	}
	if status == "refused" {
		return &msg.MsgCLIResponse{OK: false, Error: "policy: " + reason}, nil
	}
	return &msg.MsgCLIResponse{OK: true}, nil
}
