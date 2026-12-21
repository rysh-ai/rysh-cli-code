// SPDX-License-Identifier: Apache-2.0

package actors

// workspace_mcp_approval.go — the approval wait for MCP writes (T3-5b,
// design 067 "Amendment T3-5", security-lead ledger 1078).
//
// A write an approval.always_gate rule holds is refused at once, unless the
// call asks to wait (MsgCLIMCPGate.WaitApproval). Then the workspace raises
// the ordinary approval pane next to the target pane and waits for the human
// in the session: approved runs, anything else (no, a choice, no answer in
// time) is refused. The rules from the security read:
//
//   - AW-2: the pane shows the exact write, every value escaped, and the
//     approval is bound to it: the answer carries MCPGateDigest of the call
//     shown, and the MCP server runs only a call with that digest.
//   - AW-3: the answer is taken locally only. The pane answers on its own
//     subject (pane.<id>.approval.mcp.<nonce>); nothing is published on
//     pane.<id>.approval.request, so team approvals and the phone route never
//     see it, and their answers on pane.<id>.approval.response never reach it.
//   - AW-4: no self-approval: an approval pane is never a target (here and in
//     internal/mcpserve), and only the TUI, which reads the subject from the
//     pane it shows, answers it.
//   - AW-1: three denied or timed-out waits from one caller in ten minutes
//     start a cool-off for that caller.
//
// Only an approval.always_gate verdict waits. bash.deny, a policy that failed
// to load, a blocked session, the browser gate and an unknown tool are
// refused at once, as before. The workspace never blocks on a wait: it runs
// on its own goroutine and replies from there.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/meeting"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

const (
	// mcpApprovalWait is how long an MCP approval stays open.
	mcpApprovalWait = 120 * time.Second
	// A caller whose waits end denied or timed out mcpCoolOffLimit times
	// within mcpCoolOffWindow gets no further wait until the window passes.
	mcpCoolOffLimit  = 3
	mcpCoolOffWindow = 10 * time.Minute
	// mcpApprovalMaxShown bounds the arguments and the shell line as shown
	// (escaped): about 12 lines at 80 columns, so the whole write is on the
	// screen the human approves from (AW-5). A longer write is refused at once.
	mcpApprovalMaxShown = 1024
)

// mcpApprovalIO is what a wait needs from the session; the tests fake it.
type mcpApprovalIO struct {
	// groupOf is the pane group holding pane ("" if none), and whether pane is
	// itself an approval pane. Called on the actor loop.
	groupOf func(pane string) (group string, approvalPane bool)
	raise   func(group string, c *msg.MsgCreateApprovalPane) error
	destroy func(group, requestID string)
	// answers delivers the responses published on subject until stopped.
	answers func(subject string) (<-chan msg.MsgApprovalResponse, func(), error)
}

// mcpApprovalState is the open waits and the cool-off record.
type mcpApprovalState struct {
	mu      sync.Mutex
	open    map[string]bool        // target pane -> a wait is open
	fails   map[string][]time.Time // caller -> denied / timed-out waits
	now     func() time.Time       // tests move the clock
	waitFor time.Duration          // tests shorten the wait
}

func (w *WorkspaceActor) mcpApprovalState() *mcpApprovalState {
	w.mcpApprovalOnce.Do(func() {
		w.mcpApproval = &mcpApprovalState{open: map[string]bool{}, fails: map[string][]time.Time{}}
	})
	return w.mcpApproval
}

func (s *mcpApprovalState) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *mcpApprovalState) wait() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waitFor > 0 {
		return s.waitFor
	}
	return mcpApprovalWait
}

// begin opens a wait for caller on target, or says why it may not.
func (s *mcpApprovalState) begin(caller, target string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	var recent []time.Time
	for _, t := range s.fails[caller] {
		if now.Sub(t) < mcpCoolOffWindow {
			recent = append(recent, t)
		}
	}
	s.fails[caller] = recent
	if len(recent) >= mcpCoolOffLimit {
		return fmt.Errorf("caller %s is in a cool-off: %d approval waits were denied or timed out in the last %s; it may ask again after %s",
			caller, len(recent), mcpCoolOffWindow, recent[0].Add(mcpCoolOffWindow).UTC().Format(time.RFC3339))
	}
	if s.open[target] {
		return fmt.Errorf("an MCP write is already waiting for approval on pane %s", target)
	}
	s.open[target] = true
	return nil
}

func (s *mcpApprovalState) end(caller, target string, approved bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, target)
	if !approved {
		s.fails[caller] = append(s.fails[caller], s.clock())
	}
}

// mcpWaitable says whether a refusal by rule may become an approval wait.
func mcpWaitable(rule string) bool {
	return strings.HasPrefix(rule, "approval.always_gate")
}

// evaluateMCPGateForWait is evaluateMCPGate for a call that may wait: the
// shell line is checked on its own as well, so an always_gate on the tool
// never carries a bash.deny match through to an approval pane.
func evaluateMCPGateForWait(pol *policy.Policy, m *msg.MsgCLIMCPGate) (reason, rule string, waitable bool) {
	reason, rule = evaluateMCPGate(pol, m)
	if reason == "" || !mcpWaitable(rule) {
		return reason, rule, false
	}
	if cmd := strings.TrimSpace(m.ShellCommand); cmd != "" {
		in, _ := json.Marshal(map[string]string{"command": cmd})
		if act, id := pol.EvaluateToolApproval("bash", in); act == policy.ApprovalGate && !mcpWaitable(id) {
			return fmt.Sprintf("the shell input matches %s; MCP calls are never auto-approved", id), id, false
		}
	}
	return reason, rule, true
}

func mcpCallerOf(m *msg.MsgCLIMCPGate) string {
	if c := strings.TrimSpace(m.Caller); c != "" {
		return c
	}
	return "mcp"
}

// auditMCP writes one audit line for m.
func (w *WorkspaceActor) auditMCP(m *msg.MsgCLIMCPGate, status, rule, reason string) error {
	return appendMCPAudit(w.mcpAuditPath(), MCPAuditEntry{
		Time:   time.Now().UTC(),
		Caller: clipRunes(mcpCallerOf(m), 40),
		Tool:   clipRunes(m.Tool, 80),
		Target: clipRunes(meeting.Redact(m.Target), 160),
		Status: status,
		Rule:   rule,
		Reason: clipRunes(reason, 240),
	})
}

// refuseMCP audits and refuses m at once.
func (w *WorkspaceActor) refuseMCP(m *msg.MsgCLIMCPGate, reason, rule string) *msg.MsgCLIResponse {
	if err := w.auditMCP(m, "refused", rule, reason); err != nil {
		return &msg.MsgCLIResponse{OK: false, Error: "mcp audit log unavailable: " + err.Error()}
	}
	return &msg.MsgCLIResponse{OK: false, Error: "policy: " + reason}
}

// prepareMCPGate answers m at once (now), or returns the wait to run off the
// actor loop. Exactly one is set.
func (w *WorkspaceActor) prepareMCPGate(m *msg.MsgCLIMCPGate, io mcpApprovalIO) (now *msg.MsgCLIResponse, wait func() *msg.MsgCLIResponse) {
	if m == nil || !m.WaitApproval {
		return w.handleCLIMCPGate(m), nil
	}
	if msg.MCPGateDigest(m.Tool, m.Target, m.Args, m.ShellCommand) == "" {
		// Args that are not JSON, spell a character as an escape or repeat a
		// key have no digest, so no approval or OK could name the call
		// (security-lead 15446 F-1, 1565 MG-3).
		_, why := msg.MCPGateArgs(m.Args)
		return w.refuseMCP(m, fmt.Sprintf("the call's arguments cannot be shown for approval: %v", why), "mcp.args"), nil
	}
	reason, rule, waitable := evaluateMCPGateForWait(w.policy, m)
	if reason == "" {
		// Allowed outright (the browser gate is still checked there). The
		// answer names the call, as an approval does, so the MCP server can
		// hold every OK to a waiting call to one digest check.
		resp := w.handleCLIMCPGate(m)
		if resp.OK {
			resp.Output = msg.MCPGateDigest(m.Tool, m.Target, m.Args, m.ShellCommand)
		}
		return resp, nil
	}
	if !waitable {
		return w.refuseMCP(m, reason, rule), nil
	}
	if tool := strings.TrimSpace(m.Tool); tool != "send_input" && tool != "stop_pane" {
		return w.refuseMCP(m, reason+"; an approval wait is only for send_input or stop_pane", rule), nil
	}
	for _, v := range []string{string(m.Args), m.ShellCommand} {
		// Raw or shown, whichever is longer: \s{n} folds padding into a few
		// bytes on screen, and the raw bytes are what would run.
		if n := max(len(v), len(mcpEscape(v))); n > mcpApprovalMaxShown {
			return w.refuseMCP(m, fmt.Sprintf("%s; too long to show for approval (%d bytes, at most %d), so no approval is asked", reason, n, mcpApprovalMaxShown), rule), nil
		}
	}
	target := strings.TrimSpace(m.Target)
	group, approvalPane := io.groupOf(target)
	if approvalPane {
		return w.refuseMCP(m, "the target is an approval pane; an MCP write never answers an approval", "mcp.approval_pane"), nil
	}
	if group == "" {
		return w.refuseMCP(m, reason+"; the target pane is not in this session, so no approval can be asked", rule), nil
	}
	caller := mcpCallerOf(m)
	st := w.mcpApprovalState()
	if err := st.begin(caller, target); err != nil {
		return w.refuseMCP(m, reason+"; "+err.Error(), rule), nil
	}
	if err := w.auditMCP(m, "pending", rule, reason); err != nil {
		st.end(caller, target, true)
		return &msg.MsgCLIResponse{OK: false, Error: "mcp audit log unavailable: " + err.Error()}, nil
	}
	return nil, func() *msg.MsgCLIResponse {
		return w.waitMCPApproval(m, caller, target, group, rule, st, io)
	}
}

// waitMCPApproval raises the approval pane and waits for its answer.
func (w *WorkspaceActor) waitMCPApproval(m *msg.MsgCLIMCPGate, caller, target, group, rule string, st *mcpApprovalState, io mcpApprovalIO) *msg.MsgCLIResponse {
	outcome, why := "denied", "the approval was denied in the session"
	defer func() { st.end(caller, target, outcome == "approved") }()
	finish := func() *msg.MsgCLIResponse {
		if err := w.auditMCP(m, outcome, rule, why); err != nil {
			outcome = "refused"
			return &msg.MsgCLIResponse{OK: false, Error: "mcp audit log unavailable: " + err.Error()}
		}
		if outcome != "approved" {
			return &msg.MsgCLIResponse{OK: false, Error: "policy: " + why}
		}
		return &msg.MsgCLIResponse{OK: true, Output: msg.MCPGateDigest(m.Tool, m.Target, m.Args, m.ShellCommand)}
	}

	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		outcome, why = "refused", "no random answer subject: "+err.Error()
		return finish()
	}
	requestID := uuid.NewString()
	subject := msg.T("pane", target, "approval", "mcp", hex.EncodeToString(nonce[:]))
	answers, stop, err := io.answers(subject)
	if err != nil {
		outcome, why = "refused", "the approval could not be asked: "+err.Error()
		return finish()
	}
	defer stop()
	req := &msg.MsgApprovalRequest{
		RequestID:   requestID,
		Type:        msg.ApprovalTypeDestructive,
		Description: mcpApprovalText(m, caller, rule),
	}
	if err := io.raise(group, &msg.MsgCreateApprovalPane{
		RequestID:       requestID,
		SourcePaneID:    target,
		SourcePaneName:  "MCP " + mcpEscape(caller),
		ApprovalRequest: req,
		ResponseSubject: subject,
	}); err != nil {
		outcome, why = "refused", "the approval pane could not be raised: "+err.Error()
		return finish()
	}
	defer io.destroy(group, requestID)

	timer := time.NewTimer(st.wait())
	defer timer.Stop()
	for {
		select {
		case a, ok := <-answers:
			if !ok {
				outcome, why = "denied", "the approval pane closed without an answer"
				return finish()
			}
			if a.RequestID != requestID {
				continue
			}
			switch a.Decision {
			case msg.DecisionYes, msg.DecisionYesAlways: // once: an MCP approval is never remembered
				outcome, why = "approved", ""
			default:
				outcome, why = "denied", "the approval was denied in the session"
			}
			return finish()
		case <-timer.C:
			outcome, why = "timeout", fmt.Sprintf("no answer in the session within %s; not run", st.wait())
			return finish()
		}
	}
}

// mcpApprovalText is what the human reads before approving (AW-2): the write
// exactly, every value escaped, and the digest the approval is bound to.
func mcpApprovalText(m *msg.MsgCLIMCPGate, caller, rule string) string {
	var b strings.Builder
	b.WriteString("An MCP client asks to run this write in your session. It cannot answer this itself.\n")
	b.WriteString("Approve only if you expect exactly this; it runs once.\n\n")
	row := func(k, v string) { fmt.Fprintf(&b, "  %-7s %s\n", k+":", mcpEscape(v)) }
	row("caller", caller)
	row("tool", m.Tool)
	row("target", m.Target)
	row("rule", rule)
	row("args", msg.MCPArgsShown(m.Args))
	if m.ShellCommand != "" {
		row("shell", m.ShellCommand)
	}
	row("digest", msg.MCPGateDigest(m.Tool, m.Target, m.Args, m.ShellCommand))
	return b.String()
}

// mcpEscape shows s with nothing a terminal would act on and nothing hidden:
// control bytes, ANSI, format characters (bidi overrides), invalid UTF-8 and
// every blank but a single inner space become visible escapes. A run of
// spaces, or a trailing one, is shown as \s{n} (AW-5), so padding cannot push
// a tail out of sight.
func mcpEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == ' ' {
			n := len(s[i:]) - len(strings.TrimLeft(s[i:], " "))
			if n >= 2 || i+n == len(s) {
				fmt.Fprintf(&b, `\s{%d}`, n)
			} else {
				b.WriteByte(' ')
			}
			i += n
			continue
		}
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\\':
			b.WriteString(`\\`)
		case unicode.Is(unicode.Zs, r): // no-break, em, ideographic … spaces
			fmt.Fprintf(&b, `\u%04x`, r)
		case r < 0x80 && !unicode.IsGraphic(r):
			fmt.Fprintf(&b, `\x%02x`, r)
		case !unicode.IsGraphic(r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
		i += size
	}
	return b.String()
}

// mcpApprovalLiveIO is the session's side of a wait.
func (w *WorkspaceActor) mcpApprovalLiveIO() mcpApprovalIO {
	nc, pub := w.nc, w.pub
	return mcpApprovalIO{
		groupOf: func(pane string) (string, bool) {
			for _, info := range w.tabs {
				tabSnap := w.queryTabSnapshot(info.id)
				if tabSnap == nil {
					continue
				}
				g := domain.GroupOfPane(tabSnap, pane)
				if g == nil {
					continue
				}
				for _, p := range g.Panes {
					if p.ID == pane && p.PaneType == "approval" {
						return "", true
					}
				}
				return g.ID, false
			}
			return "", false
		},
		raise: func(group string, c *msg.MsgCreateApprovalPane) error {
			if pub == nil {
				return errors.New("no session bus")
			}
			return pub.Send(msg.T("pane-group", group, "inbox"), c)
		},
		destroy: func(group, requestID string) {
			if pub != nil {
				_ = pub.Send(msg.T("pane-group", group, "inbox"), &msg.MsgDestroyApprovalPane{RequestID: requestID})
			}
		},
		answers: func(subject string) (<-chan msg.MsgApprovalResponse, func(), error) {
			if nc == nil {
				return nil, nil, errors.New("no session bus")
			}
			ch := make(chan msg.MsgApprovalResponse, 4)
			sub, err := nc.Subscribe(subject, func(nm *nats.Msg) {
				var r msg.MsgApprovalResponse
				if teamApprovalsDecode(nm.Data, msg.TagApprovalResponse, &r) {
					select {
					case ch <- r:
					default:
					}
				}
			})
			if err != nil {
				return nil, nil, err
			}
			_ = nc.Flush()
			return ch, func() { _ = sub.Unsubscribe() }, nil
		},
	}
}

// dispatchCLIMCPGate answers a gate request; a wait is answered from its own
// goroutine so the workspace keeps serving the session meanwhile.
func (w *WorkspaceActor) dispatchCLIMCPGate(req *msg.RequestEnvelope, m *msg.MsgCLIMCPGate) {
	now, wait := w.prepareMCPGate(m, w.mcpApprovalLiveIO())
	if now != nil {
		_ = req.Reply(now)
		return
	}
	go func() { _ = req.Reply(wait()) }()
}
