// SPDX-License-Identifier: Apache-2.0

package needsyou

// NOTIFY-RULES (sprint 0.2.26): per-pane notify rules.
//   R1 a rule's blocked_after replaces the global after for its panes only;
//   R2 quiet hours hold non-urgent alerts until they end, approvals still go;
//   R3 tests_failed fires a failed alert for a matching pane even with
//      done_after off, and only for a failure;
//   R4 guard: no rules behaves exactly as today (PASS before and after).

import (
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

func named(id, name, reason string, since int64) Pane {
	return Pane{ID: id, Name: name, Reason: reason, Since: since}
}

func TestRulePaneBlockedAfterOverridesGlobal(t *testing.T) {
	w := NewWatcher(time.Minute, 0).WithRules([]Rule{{Pane: "build-*", BlockedAfter: 10 * time.Minute}}, time.UTC)
	panes := []Pane{named("p1", "build-cli", "prompt", 1), named("p2", "chat", "prompt", 1)}
	w.Observe(t0, panes)
	if got := w.Observe(t0.Add(time.Minute), panes); ids(got) != "p2" {
		t.Fatalf("at 1m alerted %q, want only p2 (global after; p1 has blocked_after 10m)", ids(got))
	}
	if got := w.Observe(t0.Add(9*time.Minute), panes); len(got) != 0 {
		t.Fatalf("at 9m alerted %q, want nothing", ids(got))
	}
	if got := w.Observe(t0.Add(10*time.Minute), panes); ids(got) != "p1" {
		t.Fatalf("at 10m alerted %q, want p1", ids(got))
	}
}

func TestQuietHoursHoldNonUrgent(t *testing.T) {
	night := time.Date(2026, 12, 3, 23, 0, 0, 0, time.UTC)
	w := NewWatcher(0, 0).WithRules([]Rule{{Quiet: "22:00-07:00"}}, time.UTC)
	panes := []Pane{
		named("p1", "agent", domain.AttentionReasonPrompt, 1),
		named("p2", "deploy", domain.AttentionReasonApproval, 1),
	}
	if got := w.Observe(night, panes); ids(got) != "p2" {
		t.Fatalf("at 23:00 alerted %q, want only the approval (p2)", ids(got))
	}
	if !w.Pending() {
		t.Fatal("the held prompt is not pending, so it would never be looked at again")
	}
	if got := w.Observe(night.Add(7*time.Hour+59*time.Minute), panes[:1]); len(got) != 0 {
		t.Fatalf("at 06:59 alerted %q, want nothing (still quiet)", ids(got))
	}
	if got := w.Observe(night.Add(8*time.Hour), panes[:1]); ids(got) != "p1" {
		t.Fatalf("at 07:00 alerted %q, want the held prompt (p1)", ids(got))
	}

	// urgent: none holds approvals too.
	w = NewWatcher(0, 0).WithRules([]Rule{{Quiet: "22:00-07:00", HoldApprovals: true}}, time.UTC)
	if got := w.Observe(night, panes[1:]); len(got) != 0 {
		t.Fatalf("urgent: none: alerted %q at 23:00, want the approval held", ids(got))
	}

	// Quiet is read in the configured zone, not UTC.
	ist := time.FixedZone("UTC+3", 3*3600)
	w = NewWatcher(0, 0).WithRules([]Rule{{Quiet: "22:00-07:00"}}, ist)
	if got := w.Observe(time.Date(2026, 12, 3, 20, 0, 0, 0, time.UTC), panes[:1]); len(got) != 0 {
		t.Fatalf("20:00 UTC is 23:00 local: alerted %q, want it held", ids(got))
	}
}

func TestTestsFailedRuleFires(t *testing.T) {
	rules := []Rule{{Pane: "ci", On: []string{TriggerTestsFailed}}}
	w := NewDoneWatcher(0, 0).WithRules(rules, time.UTC) // done_after off
	w.Observe(t0, []PaneState{state("ci", "go"), state("other", "go")})
	failed := func(id string) PaneState { return PaneState{ID: id, Name: id, Status: "error"} }
	got := w.Observe(t0.Add(5*time.Second), []PaneState{failed("ci"), failed("other")})
	if doneIDs(got) != "ci" || got[0].Reason != ReasonFailed {
		t.Fatalf("done = %+v, want one failed alert for ci only", got)
	}

	// A run that ends normally is not a test failure.
	w = NewDoneWatcher(0, 0).WithRules(rules, time.UTC)
	w.Observe(t0, []PaneState{state("ci", "go")})
	if got := w.Observe(t0.Add(5*time.Second), []PaneState{state("ci", "")}); len(got) != 0 {
		t.Fatalf("alerted %+v for a run that passed", got)
	}
}

// Guard: nil rules change nothing (PASS before and after the change).
func TestNoRulesSameAsToday(t *testing.T) {
	plain, ruled := NewWatcher(time.Minute, 5*time.Minute), NewWatcher(time.Minute, 5*time.Minute).WithRules(nil, time.UTC)
	steps := [][]Pane{
		{needs("p1", "approval", 1), needs("p2", "prompt", 1)},
		{needs("p1", "approval", 1)},
		{needs("p1", "approval", 2), needs("p2", "prompt", 3)},
		nil,
	}
	for i, ps := range steps {
		now := t0.Add(time.Duration(i) * 70 * time.Second)
		if a, b := ids(plain.Observe(now, ps)), ids(ruled.Observe(now, ps)); a != b {
			t.Fatalf("step %d: without rules %q, with nil rules %q", i, a, b)
		}
	}
	dp, dr := NewDoneWatcher(time.Minute, 0), NewDoneWatcher(time.Minute, 0).WithRules(nil, time.UTC)
	dsteps := [][]PaneState{{state("p1", "make")}, {{ID: "p1", Name: "p1", Status: "error"}}}
	for i, ps := range dsteps {
		now := t0.Add(time.Duration(i) * 2 * time.Minute)
		if a, b := doneIDs(dp.Observe(now, ps)), doneIDs(dr.Observe(now, ps)); a != b {
			t.Fatalf("done step %d: without rules %q, with nil rules %q", i, a, b)
		}
	}
}

// security-lead 15574 MED-1: a rule whose on: lacks needs_you still lets
// approvals through (only urgent: none in quiet hours holds them); other
// needs-you reasons stay silent for that pane.
func TestRuleWithoutNeedsYouStillSendsApprovals(t *testing.T) {
	w := NewWatcher(0, 0).WithRules([]Rule{{Pane: "ci", On: []string{TriggerTestsFailed}}}, time.UTC)
	panes := []Pane{
		named("p1", "ci", domain.AttentionReasonApproval, 1),
		named("p2", "ci", domain.AttentionReasonPrompt, 1),
	}
	if got := w.Observe(t0, panes); ids(got) != "p1" {
		t.Fatalf("alerted %q, want the approval (p1) only", ids(got))
	}
}
