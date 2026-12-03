// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asynkron/protoactor-go/actor"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/autoplan"
	"github.com/rysh-ai/rysh-cli-code/internal/bridge"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/provider"
	"github.com/rysh-ai/rysh-cli-code/internal/webauto"
)

// ---------------------------------------------------------------------------
// G14 planner/worker routing — the ##auto supervisor (root
// out/cli-core-g14-design.md "Integration plan")
//
// When a recipe (or automation.<kind>.loop / automation.loop) declares a
// `plan:` block, the run is supervised by AutoPlanActor instead of
// AutoLoopActor. The planner seat (a strong model) turns the recipe prompt
// into steps; each step runs as one pass on the executing pane (the worker
// seat: the pane's own model, a fast one); the judge seat checks the step's
// done_when; a failing step goes back to the planner (autoplan.Run).
//
// autoplan.Run blocks, so it runs on its own goroutine. The seats it calls
// reach the actor only by messages: the mailbox owns all state, and a step's
// pass end comes from the steps subject exactly as for the while-loop
// (classifyLoopStep, with the same pause grace).
// ---------------------------------------------------------------------------

// planSeatTimeout bounds one planner or judge call.
const planSeatTimeout = 2 * time.Minute

// planTranscriptTurns is how many recent messages of the worker pane a
// hand-back and the judge see.
const planTranscriptTurns = 20

// planTranscriptTimeout bounds the transcript read after each pass (a var so
// tests without an exec need not wait it out).
var planTranscriptTimeout = 3 * time.Second

// Mailbox messages from the run goroutine and its seats.
type (
	planPlanned struct{ steps []autoplan.Step }
	planStepBeg struct{ step autoplan.Step }
	planStepRes struct {
		step   autoplan.Step
		ok     bool
		reason string
	}
	planRunDone struct{ res autoplan.Result }
	planGrace   struct{ seq int }
)

// planPassEnd is how the worker's pass ended.
type planPassEnd struct{ err error }

// planStepRecord is one judged step of the run report.
type planStepRecord struct {
	step   autoplan.Step
	ok     bool
	reason string
}

// AutoPlanActor drives one planner/worker-routed ##auto run. It is spawned by
// the WorkspaceActor (startAutoPlan), registered in autoLoops (so ##auto
// status / stop reach it), and stops itself when the run ends.
type AutoPlanActor struct {
	label, recipeName, execID, sourcePaneID, outputDir string
	goal                                               string
	limits                                             autoplan.Limits

	planner, judge provider.Provider

	pub *msg.NATSPublisher
	nc  *nats.Conn
	// rearm re-sends the run budget to the exec (a fresh budget per step);
	// dispatch submits a step prompt through the kind's own path. Both capture
	// only immutable references (see loopRearmFunc / loopDispatchFor).
	rearm    func()
	dispatch func(prompt string)

	notify       *webauto.NotifyConfig
	workspacePID *actor.PID
	historyPath  string

	br        *bridge.NATSBridge
	cancel    context.CancelFunc
	ends      chan planPassEnd
	waiting   bool
	seq       int
	aborted   string // why the pane's run stopped under a step ("" = it did not)
	finished  bool
	startedAt time.Time

	plan    []autoplan.Step // the current plan
	doneN   int             // steps judged done
	current autoplan.Step
	passes  int
	records []planStepRecord

	acctTokens, acctRead, acctWrite, acctFresh, acctSamples int
}

// Receive implements actor.Actor.
func (p *AutoPlanActor) Receive(ctx actor.Context) {
	switch m := ctx.Message().(type) {
	case *actor.Started:
		p.startedAt = time.Now()
		p.ends = make(chan planPassEnd, 1)
		p.br = bridge.New(p.nc, ctx.Self(), ctx.ActorSystem(), p.pub.Codecs())
		_ = p.br.AddSubject(msg.T("pane", p.execID, "llm_prompt_execution", "steps"))
		runCtx, cancel := context.WithCancel(context.Background())
		p.cancel = cancel
		p.report(fmt.Sprintf("planning on the planner seat (at most %d steps)", p.limitsOrDefault().MaxSteps))
		self, system := ctx.Self(), ctx.ActorSystem()
		send := func(m any) { system.Root.Send(self, m) }
		seats := &planSeats{
			planner: p.planner, judge: p.judge, goal: p.goal, outputDir: p.outputDir,
			maxSteps: p.limitsOrDefault().MaxSteps, send: send, ends: p.ends,
			rearm: p.rearm, dispatch: p.dispatch, pub: p.pub, execID: p.execID,
		}
		goal, lim := p.goal, p.limits
		go func() {
			res := autoplan.Run(runCtx, goal, seats, seats, seats, lim)
			send(&planRunDone{res: res})
		}()

	case *actor.Stopping:
		if p.cancel != nil {
			p.cancel()
		}
		if p.br != nil {
			p.br.Stop()
		}

	case *planPlanned:
		p.plan = m.steps
		p.report(fmt.Sprintf("plan: %d step(s)", len(m.steps)))

	case *planStepBeg:
		p.current = m.step
		p.waiting = true
		p.passes++
		p.seq++
		p.report(fmt.Sprintf("step %d/%d on the worker: %s", p.doneN+1, p.doneN+p.remaining(), truncateStr(m.step.Do, 80)))

	case *planStepRes:
		p.records = append(p.records, planStepRecord{step: m.step, ok: m.ok, reason: m.reason})
		if m.ok {
			p.doneN++
			p.plan = dropStep(p.plan, m.step.ID)
			p.report(fmt.Sprintf("step %d done", m.step.ID))
		} else {
			p.report(fmt.Sprintf("step %d not done: %s", m.step.ID, truncateStr(m.reason, 120)))
		}

	case *msg.MsgAgenticStep:
		p.handleStep(ctx, m)

	case *planGrace:
		if m.seq == p.seq && p.waiting {
			p.endPass(planPassEnd{}) // exhausted: partial results saved, the judge decides
		}

	case *planRunDone:
		cause := planCause(m.res)
		if p.aborted != "" {
			cause = "aborted: " + p.aborted
		}
		p.finish(ctx, cause)

	case *loopStatusQuery:
		state := "planning"
		if p.waiting {
			state = fmt.Sprintf("running step %d: %s", p.current.ID, truncateStr(p.current.Do, 60))
		} else if p.passes > 0 {
			state = "judging or re-planning"
		}
		ctx.Respond(LoopStatus{
			Label: p.label, Recipe: p.recipeName, ExecID: p.execID,
			Pass: p.doneN + 1, MaxPasses: p.doneN + p.remaining(), State: state,
			StartedAt: p.startedAt,
		})

	case *loopStopRequest:
		p.report("supervision stopped by user — the in-flight step finishes but is not judged, and no further step runs")
		p.finish(ctx, "stopped by user")
	}
}

func (p *AutoPlanActor) limitsOrDefault() autoplan.Limits {
	l := p.limits
	if l.MaxSteps <= 0 {
		l.MaxSteps = webauto.DefaultPlanMaxSteps
	}
	return l
}

// remaining is the steps of the current plan from the running one on.
func (p *AutoPlanActor) remaining() int {
	if len(p.plan) == 0 {
		return 1
	}
	return len(p.plan)
}

// handleStep ends the running step's pass on its step events (Depth 0 only).
func (p *AutoPlanActor) handleStep(ctx actor.Context, m *msg.MsgAgenticStep) {
	if m.Depth != 0 || !p.waiting {
		return
	}
	switch classifyLoopStep(m.Kind, m.Origin) {
	case loopActionRunning:
		p.seq++
	case loopActionPassEnd:
		p.endPass(planPassEnd{})
	case loopActionGrace:
		p.seq++
		seq, self, system := p.seq, ctx.Self(), ctx.ActorSystem()
		time.AfterFunc(loopPassGrace, func() { system.Root.Send(self, &planGrace{seq: seq}) })
	case loopActionAbort:
		// The user (or an error) stopped the pane: the run ends, nothing is
		// handed back to the planner.
		p.aborted = abortReason(m.Kind, m.Origin)
		p.endPass(planPassEnd{err: errors.New(p.aborted)})
		p.cancel()
	}
}

func (p *AutoPlanActor) endPass(e planPassEnd) {
	p.waiting = false
	p.seq++
	p.sampleAccounting()
	select {
	case p.ends <- e:
	default:
	}
}

// finish is the single terminal path: cancel the run, report, notify, tell
// the workspace (queue/chain), stop.
func (p *AutoPlanActor) finish(ctx actor.Context, cause string) {
	if p.finished {
		return
	}
	p.finished = true
	p.cancel()
	p.report("run ended: " + cause)
	p.writeRunReport(cause)
	if n := p.notify; n != nil && n.Humanoid != "" && n.Channel != "" {
		_ = p.pub.Send(msg.T("humanoid", n.Humanoid, "inbox"), &msg.MsgHumanoidOutboundMessage{
			ChannelType: n.Channel, RecipientID: n.To,
			Content: fmt.Sprintf("rysh ##auto %s %q finished: %s (steps done: %d). Results: %s",
				p.label, p.recipeName, cause, p.doneN, p.outputDir),
		})
	}
	if p.workspacePID != nil {
		ctx.ActorSystem().Root.Send(p.workspacePID, &autoRunDoneMsg{
			Label: p.label, Recipe: p.recipeName, ExecID: p.execID, PaneID: p.sourcePaneID, Cause: cause,
		})
	}
	ctx.Stop(ctx.Self())
}

func (p *AutoPlanActor) sampleAccounting() {
	if a, ok := sampleExecAccounting(p.pub, p.execID); ok {
		p.acctTokens += a.tokens
		p.acctRead += a.read
		p.acctWrite += a.write
		p.acctFresh += a.fresh
		p.acctSamples++
	}
}

// writeRunReport writes run-report.md (latest run wins) and the history line.
func (p *AutoPlanActor) writeRunReport(cause string) {
	acct := runAccounting{tokens: p.acctTokens, read: p.acctRead, write: p.acctWrite, fresh: p.acctFresh, samples: p.acctSamples}
	report := renderPlanReport(p.label, p.recipeName, p.execID, cause, p.startedAt, time.Now(), p.passes, p.records, acct)
	path := filepath.Join(p.outputDir, "run-report.md")
	if err := os.WriteFile(path, []byte(report), 0o644); err != nil {
		slog.Warn("auto-plan: run report write failed", "path", path, "err", err)
	}
	if p.historyPath == "" {
		return
	}
	b, err := json.Marshal(runHistoryRecord{
		Started: p.startedAt.Format(time.RFC3339), Ended: time.Now().Format(time.RFC3339),
		Kind: p.label, Recipe: p.recipeName, Cause: cause, Passes: p.passes,
		Tokens: p.acctTokens, CacheRead: p.acctRead, CacheWrite: p.acctWrite, CacheFresh: p.acctFresh,
		AcctSamples: p.acctSamples,
	})
	if err != nil {
		return
	}
	f, err := os.OpenFile(p.historyPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		slog.Warn("auto-plan: history append failed", "path", p.historyPath, "err", err)
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

func (p *AutoPlanActor) report(line string) {
	_ = p.pub.SendPaneRyshOutput(p.sourcePaneID, fmt.Sprintf("\n[%s] plan %q: %s\n", p.label, p.recipeName, line))
	slog.Info("auto-plan: "+line, "recipe", p.recipeName, "exec", p.execID)
}

// ---------------------------------------------------------------------------
// The seats autoplan.Run calls, on the run goroutine. They never touch actor
// state: they message the mailbox, and wait for a pass end on ends.
// ---------------------------------------------------------------------------

type planSeats struct {
	planner, judge provider.Provider
	goal           string
	outputDir      string
	maxSteps       int
	send           func(any)
	ends           <-chan planPassEnd
	rearm          func()
	dispatch       func(string)
	pub            *msg.NATSPublisher
	execID         string
}

// Ask is the planner seat.
func (s *planSeats) Ask(ctx context.Context, prompt string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, planSeatTimeout)
	defer cancel()
	reply, err := s.planner.Complete(cctx, prompt)
	if err == nil {
		if plan, perr := autoplan.ParsePlan(reply, s.maxSteps); perr == nil && plan.GiveUp == "" {
			s.send(&planPlanned{steps: plan.Steps})
		}
	}
	return reply, err
}

// Do is the worker seat: one pass on the executing pane with a fresh budget.
func (s *planSeats) Do(ctx context.Context, st autoplan.Step) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.send(&planStepBeg{step: st})
	if s.rearm != nil {
		s.rearm()
	}
	s.dispatch(buildPlanStepPrompt(s.goal, st, st.ID, 0, s.outputDir))
	select {
	case e := <-s.ends:
		if e.err != nil {
			return "", e.err
		}
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return s.transcript(), nil
}

// Judge is the judge seat: the step's done_when against the latest saved
// result and the worker's last messages.
func (s *planSeats) Judge(ctx context.Context, st autoplan.Step, transcript string) (bool, string, error) {
	cctx, cancel := context.WithTimeout(ctx, planSeatTimeout)
	defer cancel()
	reply, err := s.judge.Complete(cctx, buildPlanJudgePrompt(st.DoneWhen, s.outputDir, transcript))
	if err != nil {
		return false, "", err
	}
	ok, reason := parseJudgeVerdict(reply)
	s.send(&planStepRes{step: st, ok: ok, reason: reason})
	return ok, reason, nil
}

// transcript is the worker pane's last messages (best effort; empty when the
// exec does not answer).
func (s *planSeats) transcript() string {
	res, err := s.pub.Request(msg.T("pane", s.execID, "llm_prompt_execution", "inbox"),
		&msg.MsgGetConversationHistory{LastN: planTranscriptTurns}, planTranscriptTimeout)
	if err != nil {
		return ""
	}
	reply, ok := res.(*msg.MsgConversationHistoryReply)
	if !ok {
		return ""
	}
	var sb strings.Builder
	for _, t := range reply.Turns {
		if strings.TrimSpace(t.Content) == "" {
			continue
		}
		fmt.Fprintf(&sb, "%s: %s\n", t.Role, t.Content)
	}
	return sb.String()
}

// ---------------------------------------------------------------------------
// Pure helpers
// ---------------------------------------------------------------------------

// buildPlanStepPrompt is the worker's prompt for one step. n/of number it when
// known (of 0 = unknown).
func buildPlanStepPrompt(goal string, st autoplan.Step, n, of int, outputDir string) string {
	num := fmt.Sprintf("%d", n)
	if of > 0 {
		num = fmt.Sprintf("%d/%d", n, of)
	}
	return fmt.Sprintf("[Plan step %s] You are carrying out ONE step of a plan toward this goal:\n%s\n\n"+
		"This step: %s\nIt is done when: %s\n\nDo only this step. Save any results under %s.",
		num, truncateStr(goal, 4000), st.Do, st.DoneWhen, outputDir)
}

// buildPlanJudgePrompt is the until-judge prompt for one step, with the
// worker's last messages before the answer instruction.
func buildPlanJudgePrompt(doneWhen, outputDir, transcript string) string {
	p := buildJudgePrompt(doneWhen, outputDir)
	if strings.TrimSpace(transcript) == "" {
		return p
	}
	if len(transcript) > judgeResultCap {
		transcript = "…" + transcript[len(transcript)-judgeResultCap:]
	}
	return strings.Replace(p, "\nAnswer with exactly",
		"\nTHE WORKER'S LAST MESSAGES:\n"+transcript+"\n\nAnswer with exactly", 1)
}

// planCause maps a run's outcome onto the causes chains and queues read
// (autoChainNext): done -> fulfilled, gave up -> unfulfilled, failed ->
// aborted.
func planCause(r autoplan.Result) string {
	switch r.Outcome {
	case autoplan.OutcomeDone:
		return "fulfilled"
	case autoplan.OutcomeGaveUp:
		return "unfulfilled: planner gave up: " + r.Reason
	}
	return "aborted: " + r.Reason
}

func dropStep(steps []autoplan.Step, id int) []autoplan.Step {
	out := make([]autoplan.Step, 0, len(steps))
	for _, s := range steps {
		if s.ID != id {
			out = append(out, s)
		}
	}
	return out
}

// renderPlanReport renders run-report.md for a routed run.
func renderPlanReport(label, recipe, execID, cause string, started, ended time.Time, passes int, records []planStepRecord, acct runAccounting) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Run report — ##auto %s %q (planner/worker)\n\n", label, recipe)
	fmt.Fprintf(&sb, "- target   : %s\n", execID)
	fmt.Fprintf(&sb, "- started  : %s\n", started.Format(time.RFC3339))
	fmt.Fprintf(&sb, "- ended    : %s (%s)\n", ended.Format(time.RFC3339), ended.Sub(started).Round(time.Second))
	fmt.Fprintf(&sb, "- end cause: %s\n", cause)
	fmt.Fprintf(&sb, "- worker passes: %d\n", passes)
	if acct.samples > 0 {
		fmt.Fprintf(&sb, "- worker tokens: %s counted (across %d sampled pass(es); planner and judge calls are not counted yet)\n",
			fmtTokens(acct.tokens), acct.samples)
	}
	sb.WriteString("\n")
	if len(records) == 0 {
		sb.WriteString("No step was judged before the run ended.\n")
		return sb.String()
	}
	sb.WriteString("| step | do | verdict | judge's reason |\n|---|---|---|---|\n")
	for _, r := range records {
		verdict := "not done"
		if r.ok {
			verdict = "done"
		}
		fmt.Fprintf(&sb, "| %d | %s | %s | %s |\n", r.step.ID, strings.ReplaceAll(truncateStr(r.step.Do, 80), "|", "\\|"),
			verdict, strings.ReplaceAll(r.reason, "|", "\\|"))
	}
	return sb.String()
}
