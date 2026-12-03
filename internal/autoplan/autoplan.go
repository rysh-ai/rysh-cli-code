// SPDX-License-Identifier: Apache-2.0

// Package autoplan is G14's planner/worker routing (root
// out/cli-core-g14-design.md): a planner seat (a strong model) makes a step
// plan, each step runs on the worker seat (a fast model) and is checked by
// the judge seat, and a step that fails is handed back to the planner for a
// revised plan. It knows nothing of models or panes: the caller binds each
// seat to its model, so every request is attributable to one seat.
package autoplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Outcomes of a run.
const (
	OutcomeDone   = "done"
	OutcomeGaveUp = "gave_up"
	OutcomeFailed = "failed"
)

// transcriptCap bounds the worker transcript a hand-back carries (its tail).
const transcriptCap = 4000

// Step is one planned step: what to do, and how the judge knows it is done.
type Step struct {
	ID       int    `json:"id"`
	Do       string `json:"do"`
	DoneWhen string `json:"done_when"`
}

// Plan is the planner's answer: steps, or a reason to give up.
type Plan struct {
	Steps  []Step `json:"steps"`
	GiveUp string `json:"give_up,omitempty"`
}

// Planner is the planner seat.
type Planner interface {
	Ask(ctx context.Context, prompt string) (string, error)
}

// Worker is the worker seat: it carries out one step and returns its transcript.
type Worker interface {
	Do(ctx context.Context, step Step) (string, error)
}

// Judge is the judge seat: is the step's done_when met?
type Judge interface {
	Judge(ctx context.Context, step Step, transcript string) (bool, string, error)
}

// Limits bound a run.
type Limits struct{ MaxSteps, MaxReplans, StepAttempts int }

func (l Limits) withDefaults() Limits {
	if l.MaxSteps <= 0 {
		l.MaxSteps = 8
	}
	if l.MaxReplans < 0 {
		l.MaxReplans = 0
	}
	if l.StepAttempts <= 0 {
		l.StepAttempts = 2
	}
	return l
}

// Result is how a run ended.
type Result struct {
	Outcome, Reason string
	Done            []Step
	Replans         int
}

const planShape = `{"steps":[{"id":1,"do":"<what to do>","done_when":"<how a checker can tell it is done>"}]}  or  {"give_up":"<why>"}`

func planPrompt(goal string, maxSteps int) string {
	return fmt.Sprintf("You are the planner. Break this goal into at most %d steps that a fast model can carry out one at a time.\n"+
		"Goal:\n%s\n\nAnswer with JSON only, exactly this shape:\n%s\n", maxSteps, goal, planShape)
}

func repairPrompt(raw string, err error) string {
	return fmt.Sprintf("Your last answer was not a valid plan (%v). Answer again with JSON only, exactly this shape:\n%s\n\nYour last answer:\n%s\n",
		err, planShape, clip(raw, 2000))
}

func replanPrompt(goal string, done []Step, failed Step, why, transcript string, maxSteps int) string {
	d, _ := json.Marshal(done)
	f, _ := json.Marshal(failed)
	return fmt.Sprintf("You are the planner. A step of your plan failed. Revise the plan for the remaining work (at most %d steps), "+
		"or give up if a human is needed.\nGoal:\n%s\n\nSteps done:\n%s\n\nThe step that failed:\n%s\nWhy it failed: %s\n\n"+
		"The end of the worker's transcript:\n%s\n\nAnswer with JSON only, exactly this shape:\n%s\n",
		maxSteps, goal, d, f, why, tail(transcript, transcriptCap), planShape)
}

// ParsePlan reads a plan: JSON (a ```json fence is allowed), 1..maxSteps steps
// each with something to do and a done_when, or a give_up reason.
func ParsePlan(raw string, maxSteps int) (Plan, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```json")
		s = strings.TrimPrefix(s, "```")
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	var p Plan
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Plan{}, fmt.Errorf("not the plan JSON: %w", err)
	}
	if strings.TrimSpace(p.GiveUp) != "" {
		return Plan{GiveUp: strings.TrimSpace(p.GiveUp)}, nil
	}
	if len(p.Steps) == 0 {
		return Plan{}, errors.New("no steps")
	}
	if len(p.Steps) > maxSteps {
		return Plan{}, fmt.Errorf("%d steps, at most %d", len(p.Steps), maxSteps)
	}
	for i, st := range p.Steps {
		if strings.TrimSpace(st.Do) == "" || strings.TrimSpace(st.DoneWhen) == "" {
			return Plan{}, fmt.Errorf("step %d needs both do and done_when", i+1)
		}
	}
	return p, nil
}

// ask gets a plan from the planner, with one repair turn for an invalid one.
func ask(ctx context.Context, p Planner, prompt string, maxSteps int) (Plan, error) {
	raw, err := p.Ask(ctx, prompt)
	if err != nil {
		return Plan{}, err
	}
	plan, perr := ParsePlan(raw, maxSteps)
	if perr == nil {
		return plan, nil
	}
	raw, err = p.Ask(ctx, repairPrompt(raw, perr))
	if err != nil {
		return Plan{}, err
	}
	if plan, perr = ParsePlan(raw, maxSteps); perr != nil {
		return Plan{}, fmt.Errorf("no plan: %w", perr)
	}
	return plan, nil
}

// runStep tries a step up to attempts times: the worker does it, the judge
// checks it.
func runStep(ctx context.Context, w Worker, j Judge, st Step, attempts int) (ok bool, why, transcript string) {
	for a := 0; a < attempts && ctx.Err() == nil; a++ {
		t, err := w.Do(ctx, st)
		transcript = t
		if err != nil {
			why = "the worker failed: " + err.Error()
			continue
		}
		done, reason, err := j.Judge(ctx, st, t)
		if err != nil {
			why = "the judge failed: " + err.Error()
			continue
		}
		if done {
			return true, "", t
		}
		why = reason
	}
	return false, why, transcript
}

// Run carries out goal: plan, execute step by step, hand back on failure.
func Run(ctx context.Context, goal string, p Planner, w Worker, j Judge, lim Limits) Result {
	lim = lim.withDefaults()
	res := Result{}
	plan, err := ask(ctx, p, planPrompt(goal, lim.MaxSteps), lim.MaxSteps)
	if err != nil {
		res.Outcome, res.Reason = OutcomeFailed, err.Error()
		if !strings.HasPrefix(res.Reason, "no plan") {
			res.Reason = "no plan: " + res.Reason
		}
		return res
	}
	queue := plan.Steps
	for {
		if plan.GiveUp != "" {
			res.Outcome, res.Reason = OutcomeGaveUp, plan.GiveUp
			return res
		}
		if len(queue) == 0 {
			res.Outcome = OutcomeDone
			return res
		}
		if err := ctx.Err(); err != nil {
			res.Outcome, res.Reason = OutcomeFailed, err.Error()
			return res
		}
		st := queue[0]
		ok, why, transcript := runStep(ctx, w, j, st, lim.StepAttempts)
		if ok {
			res.Done = append(res.Done, st)
			queue = queue[1:]
			continue
		}
		if err := ctx.Err(); err != nil { // cancelled: not the plan's fault, nothing to hand back
			res.Outcome, res.Reason = OutcomeFailed, err.Error()
			return res
		}
		if res.Replans >= lim.MaxReplans {
			res.Outcome = OutcomeFailed
			res.Reason = fmt.Sprintf("step %d failed (%s) and the re-plan limit (%d) is reached", st.ID, why, lim.MaxReplans)
			return res
		}
		res.Replans++
		plan, err = ask(ctx, p, replanPrompt(goal, res.Done, st, why, transcript, lim.MaxSteps), lim.MaxSteps)
		if err != nil {
			res.Outcome, res.Reason = OutcomeFailed, "re-plan: "+err.Error()
			return res
		}
		queue = plan.Steps
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
