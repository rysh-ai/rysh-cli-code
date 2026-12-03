// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asynkron/protoactor-go/actor"

	sharedmsg "github.com/rysh-ai/rysh-cli-shared/msg"

	"github.com/rysh-ai/rysh-cli-code/internal/autoplan"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/webauto"
)

// G14 wired into ##auto (root out/cli-core-g14-design.md "Integration plan"):
// AutoPlanActor asks the planner seat for a step plan, runs each step as one
// pass on the executing pane (the worker seat), checks it with the judge
// seat, and hands a failing step back to the planner. These drive the actor
// end to end over an in-process NATS: the "pane" is a dispatch closure that
// answers each prompt with step events on the real steps subject.

// g14Seat is a scripted planner or judge seat: one reply per call, in order
// (the last one repeats), and every prompt it saw.
type g14Seat struct {
	mu      sync.Mutex
	replies []string
	prompts []string
}

func (s *g14Seat) Name() string { return "g14-fake" }

func (s *g14Seat) Complete(_ context.Context, prompt string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompts = append(s.prompts, prompt)
	i := len(s.prompts) - 1
	if i >= len(s.replies) {
		i = len(s.replies) - 1
	}
	return s.replies[i], nil
}

func (s *g14Seat) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prompts...)
}

// g14Done forwards the run's autoRunDoneMsg to the test.
type g14Done struct{ ch chan *autoRunDoneMsg }

func (d *g14Done) Receive(ctx actor.Context) {
	if m, ok := ctx.Message().(*autoRunDoneMsg); ok {
		d.ch <- m
	}
}

type g14Rig struct {
	t        *testing.T
	system   *actor.ActorSystem
	pub      *msg.NATSPublisher
	done     chan *autoRunDoneMsg
	dir      string
	mu       sync.Mutex
	prompts  []string
	rearms   int
	endWith  func(n int) (kind, origin string) // the step event that ends dispatch n (1-based)
	execID   string
	loopPID  *actor.PID
	planner  *g14Seat
	judge    *g14Seat
	history  string
	lastPlan *AutoPlanActor
}

func newG14Rig(t *testing.T, planner, judge []string) *g14Rig {
	// No exec answers here: do not wait out the transcript and accounting reads.
	oldT, oldA := planTranscriptTimeout, execAccountingTimeout
	planTranscriptTimeout, execAccountingTimeout = 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { planTranscriptTimeout, execAccountingTimeout = oldT, oldA })
	nc := newABLATestNATS(t)
	r := &g14Rig{
		t:       t,
		system:  actor.NewActorSystem(),
		pub:     msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry()),
		done:    make(chan *autoRunDoneMsg, 1),
		dir:     t.TempDir(),
		execID:  "g14pane",
		planner: &g14Seat{replies: planner},
		judge:   &g14Seat{replies: judge},
		endWith: func(int) (string, string) { return sharedmsg.StepDone, "" },
	}
	r.history = filepath.Join(r.dir, "run-history.jsonl")
	t.Cleanup(r.system.Shutdown)
	ws := r.system.Root.Spawn(actor.PropsFromProducer(func() actor.Actor { return &g14Done{ch: r.done} }))
	p := &AutoPlanActor{
		label: "task", recipeName: "g14", execID: r.execID, sourcePaneID: r.execID,
		outputDir: r.dir, goal: "ship the widget",
		limits:  autoplan.Limits{MaxSteps: 8, MaxReplans: 2, StepAttempts: 2},
		planner: r.planner, judge: r.judge,
		pub: r.pub, nc: nc, workspacePID: ws, historyPath: r.history,
		rearm: func() { r.mu.Lock(); r.rearms++; r.mu.Unlock() },
		dispatch: func(prompt string) {
			r.mu.Lock()
			r.prompts = append(r.prompts, prompt)
			n := len(r.prompts)
			r.mu.Unlock()
			kind, origin := r.endWith(n)
			go func() {
				subject := msg.T("pane", r.execID, "llm_prompt_execution", "steps")
				_ = r.pub.Send(subject, &msg.MsgAgenticStep{Kind: sharedmsg.StepRunStart})
				_ = r.pub.Send(subject, &msg.MsgAgenticStep{Kind: kind, Origin: origin})
			}()
		},
	}
	r.lastPlan = p
	return r
}

func (r *g14Rig) start() {
	r.loopPID = r.system.Root.Spawn(actor.PropsFromProducer(func() actor.Actor { return r.lastPlan }))
}

func (r *g14Rig) wait() *autoRunDoneMsg {
	r.t.Helper()
	select {
	case m := <-r.done:
		return m
	case <-time.After(15 * time.Second):
		r.t.Fatal("the plan run never finished")
		return nil
	}
}

func (r *g14Rig) dispatched() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.prompts...)
}

const g14TwoSteps = `{"steps":[{"id":1,"do":"write the parser","done_when":"parser.go exists"},{"id":2,"do":"write the tests","done_when":"tests pass"}]}`

func TestAutoPlanRunsEachStepOnTheWorkerAndEndsFulfilled(t *testing.T) {
	r := newG14Rig(t, []string{g14TwoSteps}, []string{"YES\nok"})
	r.start()
	m := r.wait()
	if m.Cause != "fulfilled" || m.Label != "task" || m.Recipe != "g14" || m.ExecID != r.execID {
		t.Fatalf("done message %+v", m)
	}
	got := r.dispatched()
	if len(got) != 2 || !strings.Contains(got[0], "write the parser") || !strings.Contains(got[1], "write the tests") {
		t.Fatalf("the worker must get one pass per step, in order: %q", got)
	}
	if !strings.Contains(got[0], "parser.go exists") || !strings.Contains(got[0], "ship the widget") {
		t.Fatalf("a step prompt carries the goal and its done_when: %q", got[0])
	}
	r.mu.Lock()
	rearms := r.rearms
	r.mu.Unlock()
	if rearms != 2 {
		t.Fatalf("each step gets a fresh budget: rearms=%d", rearms)
	}
	if p := r.planner.seen(); len(p) != 1 || !strings.Contains(p[0], "ship the widget") {
		t.Fatalf("one planner call on the goal: %q", p)
	}
	if j := r.judge.seen(); len(j) != 2 || !strings.Contains(j[0], "parser.go exists") || !strings.Contains(j[1], "tests pass") {
		t.Fatalf("the judge checks each step's done_when: %q", j)
	}
	rep, err := os.ReadFile(filepath.Join(r.dir, "run-report.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"planner/worker", "end cause: fulfilled", "write the parser", "write the tests"} {
		if !strings.Contains(string(rep), want) {
			t.Errorf("run report lacks %q:\n%s", want, rep)
		}
	}
	line, err := os.ReadFile(r.history)
	if err != nil {
		t.Fatal(err)
	}
	var rec runHistoryRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(line))), &rec); err != nil || rec.Cause != "fulfilled" || rec.Passes != 2 || rec.Kind != "task" {
		t.Fatalf("history line %q: %+v %v", line, rec, err)
	}
}

func TestAutoPlanHandsAFailingStepBackToThePlanner(t *testing.T) {
	replan := `{"steps":[{"id":3,"do":"fix the tests another way","done_when":"tests pass"}]}`
	// Step 1 YES; step 2 NO twice (its two attempts); the re-planned step YES.
	r := newG14Rig(t, []string{g14TwoSteps, replan}, []string{"YES\nok", "NO\nthe tests fail", "NO\nstill failing", "YES\nok"})
	r.start()
	if m := r.wait(); m.Cause != "fulfilled" {
		t.Fatalf("cause %q", m.Cause)
	}
	p := r.planner.seen()
	if len(p) != 2 || !strings.Contains(p[1], "write the tests") || !strings.Contains(p[1], "still failing") {
		t.Fatalf("the hand-back names the failing step and the judge's reason: %q", p)
	}
	got := r.dispatched()
	if len(got) != 4 || !strings.Contains(got[3], "fix the tests another way") {
		t.Fatalf("dispatches %q", got)
	}
}

func TestAutoPlanGiveUpIsUnfulfilled(t *testing.T) {
	r := newG14Rig(t, []string{`{"give_up":"the goal needs credentials"}`}, []string{"YES"})
	r.start()
	m := r.wait()
	if !strings.HasPrefix(m.Cause, "unfulfilled") || !strings.Contains(m.Cause, "credentials") {
		t.Fatalf("cause %q", m.Cause)
	}
	if len(r.dispatched()) != 0 {
		t.Fatal("a plan that gives up runs nothing")
	}
}

func TestAutoPlanUserCancelStopsTheRun(t *testing.T) {
	r := newG14Rig(t, []string{g14TwoSteps}, []string{"YES"})
	r.endWith = func(int) (string, string) { return sharedmsg.StepPaused, sharedmsg.StoppedReasonCancelled }
	r.start()
	m := r.wait()
	if !strings.HasPrefix(m.Cause, "aborted") {
		t.Fatalf("a user cancel aborts the run: %q", m.Cause)
	}
	if n := len(r.dispatched()); n != 1 {
		t.Fatalf("nothing is dispatched after the cancel: %d", n)
	}
	if n := len(r.planner.seen()); n != 1 {
		t.Fatalf("a cancel is not handed back to the planner: %d planner calls", n)
	}
}

func TestAutoPlanStopAndStatus(t *testing.T) {
	r := newG14Rig(t, []string{g14TwoSteps}, []string{"YES"})
	r.endWith = func(int) (string, string) { return sharedmsg.StepRunStart, "" } // the step never ends
	r.start()
	deadline := time.Now().Add(5 * time.Second)
	for len(r.dispatched()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("step 1 never dispatched")
		}
		time.Sleep(10 * time.Millisecond)
	}
	res, err := r.system.Root.RequestFuture(r.loopPID, &loopStatusQuery{}, 2*time.Second).Result()
	if err != nil {
		t.Fatal(err)
	}
	st, ok := res.(LoopStatus)
	if !ok || st.Recipe != "g14" || st.Pass != 1 || st.MaxPasses != 2 || !strings.Contains(st.State, "step 1") {
		t.Fatalf("status %+v", res)
	}
	r.system.Root.Send(r.loopPID, &loopStopRequest{})
	if m := r.wait(); m.Cause != "stopped by user" {
		t.Fatalf("cause %q", m.Cause)
	}
}

func TestPlanStepPromptAndCause(t *testing.T) {
	p := buildPlanStepPrompt("goal X", autoplan.Step{ID: 2, Do: "do Y", DoneWhen: "Z holds"}, 2, 3, "/out")
	for _, want := range []string{"goal X", "do Y", "Z holds", "2/3", "/out"} {
		if !strings.Contains(p, want) {
			t.Errorf("step prompt lacks %q: %q", want, p)
		}
	}
	for outcome, want := range map[string]string{
		autoplan.OutcomeDone:   "fulfilled",
		autoplan.OutcomeGaveUp: "unfulfilled: planner gave up: why",
		autoplan.OutcomeFailed: "aborted: why", // design: done/gave_up/failed -> fulfilled/unfulfilled/aborted
	} {
		if got := planCause(autoplan.Result{Outcome: outcome, Reason: "why"}); got != want {
			t.Errorf("%s -> %q, want %q", outcome, got, want)
		}
	}
}

// Which runs are routed: a plan: block on any tier turns it on; one without a
// model refuses the run (it never plans on the worker's model); web recipes
// are refused until their dispatch path is wired.
func TestAutoPlanFor(t *testing.T) {
	w := &WorkspaceActor{cfg: config.Config{Automation: config.AutomationConfig{
		Loop: &webauto.LoopConfig{Plan: &webauto.PlanConfig{Model: "claude-opus-5-5", Effort: "high"}},
	}}}
	var out strings.Builder
	p, on, ok := w.autoPlanFor(&out, "task", &webauto.Automation{}, nil)
	if !ok || !on || p.Model != "claude-opus-5-5" || p.MaxSteps != webauto.DefaultPlanMaxSteps {
		t.Fatalf("automation.loop.plan routes a task run: %+v on=%v ok=%v", p, on, ok)
	}

	plain := &WorkspaceActor{}
	if _, on, ok := plain.autoPlanFor(&out, "task", &webauto.Automation{}, nil); on || !ok {
		t.Fatalf("no plan block: today's path (on=%v ok=%v)", on, ok)
	}

	out.Reset()
	noModel := &webauto.Automation{Loop: &webauto.LoopConfig{Plan: &webauto.PlanConfig{MaxSteps: 3}}}
	if _, _, ok := plain.autoPlanFor(&out, "task", noModel, nil); ok || !strings.Contains(out.String(), "plan.model") || plain.ryshFail == nil {
		t.Fatalf("a plan block without a model refuses the run: ok=%v out=%q", ok, out.String())
	}

	out.Reset()
	web := &WorkspaceActor{}
	if _, _, ok := web.autoPlanFor(&out, "web", &webauto.Automation{}, &webauto.LoopConfig{Plan: &webauto.PlanConfig{Model: "m"}}); ok || !strings.Contains(out.String(), "not available for web") {
		t.Fatalf("a routed web run is refused, never run unrouted: ok=%v out=%q", ok, out.String())
	}
}
