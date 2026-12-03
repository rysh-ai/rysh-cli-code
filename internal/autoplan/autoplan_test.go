// SPDX-License-Identifier: Apache-2.0

package autoplan

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// G14 (root out/cli-core-g14-design.md): plan on a strong model, execute each
// step on a fast one, hand back to the planner on failure. Scripted fakes per
// seat; every request is recorded with its seat.

type call struct{ seat, prompt string }

type script struct {
	calls   []call
	planner []string // answers in order
	worker  func(step Step, attempt int) (string, error)
	judge   func(step Step, transcript string) (bool, string)
	tries   map[int]int
}

func (s *script) Ask(_ context.Context, prompt string) (string, error) {
	s.calls = append(s.calls, call{"planner", prompt})
	if len(s.planner) == 0 {
		return "", errors.New("planner script exhausted")
	}
	a := s.planner[0]
	s.planner = s.planner[1:]
	return a, nil
}

func (s *script) Do(_ context.Context, step Step) (string, error) {
	if s.tries == nil {
		s.tries = map[int]int{}
	}
	s.tries[step.ID]++
	s.calls = append(s.calls, call{"worker", step.Do})
	return s.worker(step, s.tries[step.ID])
}

func (s *script) Judge(_ context.Context, step Step, transcript string) (bool, string, error) {
	s.calls = append(s.calls, call{"judge", step.DoneWhen})
	ok, why := s.judge(step, transcript)
	return ok, why, nil
}

func run(s *script, lim Limits) Result {
	return Run(context.Background(), "ship the feature", s, s, s, lim)
}

var lim = Limits{MaxSteps: 8, MaxReplans: 2, StepAttempts: 2}

func TestAllStepsDone(t *testing.T) {
	s := &script{
		planner: []string{`{"steps":[{"id":1,"do":"write test","done_when":"test exists"},{"id":2,"do":"make it pass","done_when":"test passes"}]}`},
		worker:  func(Step, int) (string, error) { return "ok", nil },
		judge:   func(Step, string) (bool, string) { return true, "" },
	}
	res := run(s, lim)
	if res.Outcome != OutcomeDone || len(res.Done) != 2 || res.Replans != 0 {
		t.Fatalf("%+v", res)
	}
	want := []call{{"planner", ""}, {"worker", "write test"}, {"judge", "test exists"}, {"worker", "make it pass"}, {"judge", "test passes"}}
	if len(s.calls) != len(want) {
		t.Fatalf("calls %+v", s.calls)
	}
	for i, c := range want {
		if s.calls[i].seat != c.seat || (c.prompt != "" && s.calls[i].prompt != c.prompt) {
			t.Fatalf("call %d = %+v, want %+v", i, s.calls[i], c)
		}
	}
	if !strings.Contains(s.calls[0].prompt, "ship the feature") || !strings.Contains(s.calls[0].prompt, `"steps"`) {
		t.Fatalf("the plan prompt must carry the goal and the JSON shape: %q", s.calls[0].prompt)
	}
}

func TestInvalidPlanGetsOneRepair(t *testing.T) {
	s := &script{
		planner: []string{"here is my plan: do stuff", `{"steps":[{"id":1,"do":"x","done_when":"y"}]}`},
		worker:  func(Step, int) (string, error) { return "ok", nil },
		judge:   func(Step, string) (bool, string) { return true, "" },
	}
	if res := run(s, lim); res.Outcome != OutcomeDone {
		t.Fatalf("one repair must be allowed: %+v", res)
	}
	s2 := &script{planner: []string{"nope", "still nope"}}
	if res := run(s2, lim); res.Outcome != OutcomeFailed || !strings.Contains(res.Reason, "no plan") {
		t.Fatalf("two bad plans: %+v", res)
	}
}

func TestFailingStepHandsBackAndReplans(t *testing.T) {
	s := &script{
		planner: []string{
			`{"steps":[{"id":1,"do":"a","done_when":"A"},{"id":2,"do":"b","done_when":"B"}]}`,
			`{"steps":[{"id":3,"do":"b2","done_when":"B2"}]}`,
		},
		worker: func(st Step, _ int) (string, error) { return "transcript of " + st.Do, nil },
		judge: func(st Step, _ string) (bool, string) {
			if st.ID == 2 {
				return false, "tests still red"
			}
			return true, ""
		},
	}
	res := run(s, lim)
	if res.Outcome != OutcomeDone || res.Replans != 1 || len(res.Done) != 2 || res.Done[1].ID != 3 {
		t.Fatalf("%+v", res)
	}
	if s.tries[2] != lim.StepAttempts {
		t.Fatalf("step 2 tried %d times, want %d", s.tries[2], lim.StepAttempts)
	}
	var replan string
	for _, c := range s.calls {
		if c.seat == "planner" && strings.Contains(c.prompt, "failed") {
			replan = c.prompt
		}
	}
	for _, w := range []string{`"b"`, "tests still red", "transcript of b", `"a"`} {
		if !strings.Contains(replan, w) {
			t.Errorf("the hand-back must carry %s:\n%s", w, replan)
		}
	}
}

func TestGiveUpAndReplanCap(t *testing.T) {
	s := &script{
		planner: []string{`{"steps":[{"id":1,"do":"a","done_when":"A"}]}`, `{"give_up":"needs a human"}`},
		worker:  func(Step, int) (string, error) { return "", errors.New("crashed") },
		judge:   func(Step, string) (bool, string) { return true, "" },
	}
	if res := run(s, lim); res.Outcome != OutcomeGaveUp || res.Reason != "needs a human" {
		t.Fatalf("give_up: %+v", res)
	}
	always := `{"steps":[{"id":1,"do":"a","done_when":"A"}]}`
	s2 := &script{
		planner: []string{always, always, always, always},
		worker:  func(Step, int) (string, error) { return "x", nil },
		judge:   func(Step, string) (bool, string) { return false, "no" },
	}
	if res := run(s2, lim); res.Outcome != OutcomeFailed || res.Replans != lim.MaxReplans {
		t.Fatalf("replan cap: %+v", res)
	}
}

func TestMaxSteps(t *testing.T) {
	big := `{"steps":[` + strings.TrimSuffix(strings.Repeat(`{"id":1,"do":"a","done_when":"A"},`, 9), ",") + `]}`
	if _, err := ParsePlan(big, 8); err == nil {
		t.Fatal("a plan over max_steps must be refused")
	}
	if _, err := ParsePlan(`{"steps":[{"id":1,"do":"","done_when":"A"}]}`, 8); err == nil {
		t.Fatal("a step with nothing to do must be refused")
	}
	if p, err := ParsePlan("```json\n{\"steps\":[{\"id\":1,\"do\":\"a\",\"done_when\":\"b\"}]}\n```", 8); err != nil || len(p.Steps) != 1 {
		t.Fatalf("a fenced JSON plan must parse: %v", err)
	}
}

// A cancelled run (the user stopped the pane) ends at once: the step is not
// retried and nothing is handed back to the planner.
func TestRunStopsOnACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &script{
		planner: []string{`{"steps":[{"id":1,"do":"a","done_when":"b"}]}`, `{"steps":[{"id":2,"do":"c","done_when":"d"}]}`},
		worker:  func(Step, int) (string, error) { cancel(); return "", context.Canceled },
		judge:   func(Step, string) (bool, string) { return true, "" },
	}
	res := Run(ctx, "goal", s, s, s, lim)
	workers, planners := 0, 0
	for _, c := range s.calls {
		switch c.seat {
		case "worker":
			workers++
		case "planner":
			planners++
		}
	}
	if res.Outcome != OutcomeFailed || workers != 1 || planners != 1 {
		t.Fatalf("outcome %q, worker calls %d, planner calls %d", res.Outcome, workers, planners)
	}
}
