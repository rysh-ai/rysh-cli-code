// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/actors"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// Turn evidence for `rysh prompt` (A4-3b): "done" counts only for a run that
// started for this prompt. Before, the first "done" on any pane's status
// subject was taken, so a prompt nothing ever answered reported success.

// runNoTurn is the --json status of a prompt no agent turn answered. It exits
// runExitError.
const runNoTurn = "no_turn"

func textSent(b bool) *bool { return &b }

// promptProbeTimeout bounds the look at the pane before a prompt is sent.
const promptProbeTimeout = 5 * time.Second

// paneRequester is the part of *cli.Client the probe needs.
type paneRequester interface {
	RequestFromSubject(subject string, message interface{}, timeout time.Duration) (interface{}, error)
}

// probePromptPane returns why the pane cannot take a prompt, or nil. A pane
// running claude, codex, ... is refused: a prompt message drives rysh's own
// model beside that agent and never reaches it (F-25), so its "done" would say
// nothing about the agent the caller meant.
func probePromptPane(c paneRequester, paneID string) *runOutcome {
	reply, err := c.RequestFromSubject(msg.T("pane", paneID, "snapshot"),
		&msg.MsgGetPaneSnapshot{LayoutOnly: true}, promptProbeTimeout)
	if err != nil {
		return &runOutcome{Status: "error", ExitCode: runExitError, Sent: textSent(false),
			Detail: fmt.Sprintf("pane %s did not answer (a full pane id is needed; the pane may have exited); nothing was sent: %v", paneID, err)}
	}
	snap, ok := reply.(*msg.MsgPaneSnapshotReply)
	if !ok || !actors.IsAgentProgram(snap.Snapshot.Program) {
		return nil
	}
	return &runOutcome{Status: runNoTurn, ExitCode: runExitError, Sent: textSent(false),
		Detail: fmt.Sprintf("pane %s is running %s: a prompt goes to rysh's own model and never reaches it, so nothing was sent; use: rysh ansa send %s -- <text>",
			paneID, snap.Snapshot.Program, paneID)}
}

// promptTurn follows one prompt's run over the pane's status, output and
// approval events, which arrive on separate goroutines.
//
// The run is ours from its "planning" status, which names the prompt's
// RequestID. Without --pane-id no id travels (reqID ""), and the first unnamed
// run that starts after the submit is taken. Events that raced ahead of
// "planning" are held and replayed once the run is known.
type promptTurn struct {
	reqID string
	push  func(runEvent)
	print func(*msg.MsgAgenticOutput)

	mu      sync.Mutex
	orch    string
	pending []heldEvent
	text    strings.Builder
}

type heldEvent struct {
	orch string
	do   func()
}

// maxHeldEvents bounds what is held before the run is known.
const maxHeldEvents = 4096

func (p *promptTurn) hold(orch string, do func()) {
	if orch != "" && len(p.pending) < maxHeldEvents {
		p.pending = append(p.pending, heldEvent{orch, do})
	}
}

func (p *promptTurn) status(st *msg.MsgAgenticStatus) {
	p.mu.Lock()
	defer p.mu.Unlock()
	report := func() { p.push(runEvent{Kind: runEvPhase, Phase: st.Phase}) }
	switch {
	case p.orch != "":
		if st.OrchestratorID == p.orch {
			report()
		}
	case st.Phase == "planning" && st.OrchestratorID != "" && st.RequestID == p.reqID:
		p.orch = st.OrchestratorID
		for _, h := range p.pending {
			if h.orch == p.orch {
				h.do()
			}
		}
		p.pending = nil
	default:
		p.hold(st.OrchestratorID, report)
	}
}

// output and approval take every run's events once ours has started: a
// sub-agent reports under its own id, and its approval must still fail closed.
func (p *promptTurn) output(out *msg.MsgAgenticOutput) {
	p.mu.Lock()
	defer p.mu.Unlock()
	take := func() {
		if out.Type == "text" {
			p.text.WriteString(out.Content)
		}
		p.print(out)
	}
	if p.orch == "" {
		p.hold(out.OrchestratorID, take)
		return
	}
	take()
}

func (p *promptTurn) approval(req *msg.MsgApprovalRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	report := func() {
		p.push(runEvent{Kind: runEvApproval, Detail: fmt.Sprintf("approval requested (%s): %s", req.Type, req.Description)})
	}
	if p.orch == "" {
		p.hold(req.OrchestratorID, report)
		return
	}
	report()
}

// result is the outcome to report, with the text the turn wrote: a wait that
// ended with no run of ours is no_turn, not a slow turn.
func (p *promptTurn) result(o runOutcome, waited time.Duration) (runOutcome, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.orch == "" && o.Status == "timeout" {
		o = runOutcome{Status: runNoTurn, ExitCode: runExitError, Sent: textSent(true),
			Detail: fmt.Sprintf("no agent turn started for this prompt within %v", waited)}
	}
	return o, p.text.String()
}
