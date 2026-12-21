// SPDX-License-Identifier: Apache-2.0

package needsyou

// NOTIFY-RULES step 3 (sprint 0.2.26): cost_over and quiet hours for the
// SPEND-ALERT tracker's alerts.
//   C1 a rule with cost_over:<pct> sends its panes' spend alerts only at or
//      above that level; other panes keep every level;
//   C2 in a rule's quiet hours a spend alert below 100 waits, the highest per
//      pane and scope, and goes out once when they end;
//   C3 100 % is urgent in quiet hours unless the rule says urgent: none;
//   C4 guard: a rule without cost_over or quiet leaves spend alerts as they
//      are, and so do no rules (PASS before and after);
//   C5 Run applies the rules to the spend alerts it gets from the bus.

import (
	"context"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func spendAt(pane, name string, level int) Alert {
	return Alert{Event: EventSpend, Reason: ReasonSpend, PaneID: pane, PaneName: name, Level: level, Scope: msg.UsageScopePane}
}

func spendLevels(as []Alert) []int {
	out := []int{}
	for _, a := range as {
		out = append(out, a.Level)
	}
	sort.Ints(out)
	return out
}

func sameInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestCostOverRuleFloorsSpendLevels(t *testing.T) {
	f := newSpendFilter([]Rule{{Pane: "build-*", On: []string{TriggerCostOver}, CostOverLevel: 90}}, time.UTC)
	if got := f.Offer(t0, spendAt("p1", "build-cli", 75)); len(got) != 0 {
		t.Fatalf("build-cli at 75%%: sent %v, want nothing (cost_over:90)", spendLevels(got))
	}
	if got := f.Offer(t0, spendAt("p1", "build-cli", 90)); !sameInts(spendLevels(got), []int{90}) {
		t.Fatalf("build-cli at 90%%: sent %v, want [90]", spendLevels(got))
	}
	if got := f.Offer(t0, spendAt("p2", "chat", 75)); !sameInts(spendLevels(got), []int{75}) {
		t.Fatalf("chat at 75%% (no rule): sent %v, want [75]", spendLevels(got))
	}
	all := newSpendFilter([]Rule{{Pane: "build-*", On: []string{TriggerCostOver}}}, time.UTC)
	if got := all.Offer(t0, spendAt("p1", "build-cli", 75)); !sameInts(spendLevels(got), []int{75}) {
		t.Fatalf("cost_over without a level at 75%%: sent %v, want [75]", spendLevels(got))
	}
}

func TestQuietHoursHoldSpendUntilTheyEnd(t *testing.T) {
	night := time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC)
	f := newSpendFilter([]Rule{{Pane: "build-*", Quiet: "22:00-07:00"}}, time.UTC)
	if got := f.Offer(night, spendAt("p1", "build-cli", 75)); len(got) != 0 {
		t.Fatalf("75%% in quiet hours: sent %v, want it held", spendLevels(got))
	}
	if got := f.Offer(night.Add(time.Hour), spendAt("p1", "build-cli", 90)); len(got) != 0 {
		t.Fatalf("90%% in quiet hours: sent %v, want it held", spendLevels(got))
	}
	if got := f.Offer(night, spendAt("p2", "chat", 75)); !sameInts(spendLevels(got), []int{75}) {
		t.Fatalf("chat (no quiet rule) at 75%%: sent %v, want [75]", spendLevels(got))
	}
	if got := f.Due(night.Add(7*time.Hour + 59*time.Minute)); len(got) != 0 {
		t.Fatalf("06:59: due %v, want nothing yet", spendLevels(got))
	}
	got := f.Due(night.Add(8 * time.Hour))
	if !sameInts(spendLevels(got), []int{90}) || got[0].PaneID != "p1" || got[0].PaneName != "build-cli" {
		t.Fatalf("07:00: due %+v, want the one highest held alert (build-cli 90%%)", got)
	}
	if again := f.Due(night.Add(9 * time.Hour)); len(again) != 0 {
		t.Fatalf("08:00: due %v again, want each held alert sent once", spendLevels(again))
	}
}

func TestSpendAt100IsUrgentInQuietHours(t *testing.T) {
	night := time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC)
	f := newSpendFilter([]Rule{{Pane: "*", Quiet: "22:00-07:00"}}, time.UTC)
	if got := f.Offer(night, spendAt("p1", "build-cli", 100)); !sameInts(spendLevels(got), []int{100}) {
		t.Fatalf("100%% in quiet hours: sent %v, want [100] (urgent)", spendLevels(got))
	}
	none := newSpendFilter([]Rule{{Pane: "*", Quiet: "22:00-07:00", HoldApprovals: true}}, time.UTC)
	if got := none.Offer(night, spendAt("p1", "build-cli", 100)); len(got) != 0 {
		t.Fatalf("100%% with urgent: none: sent %v, want it held", spendLevels(got))
	}
	if got := none.Due(night.Add(8 * time.Hour)); !sameInts(spendLevels(got), []int{100}) {
		t.Fatalf("07:00 with urgent: none: due %v, want [100]", spendLevels(got))
	}
}

func TestRuleWithoutCostOverLeavesSpendAlone(t *testing.T) {
	for name, f := range map[string]*spendFilter{
		"no rules":          newSpendFilter(nil, time.UTC),
		"blocked_after":     newSpendFilter([]Rule{{Pane: "build-*", BlockedAfter: 10 * time.Minute}}, time.UTC),
		"needs_you only":    newSpendFilter([]Rule{{Pane: "build-*", On: []string{TriggerNeedsYou}}}, time.UTC),
		"tests_failed":      newSpendFilter([]Rule{{Pane: "*", On: []string{TriggerTestsFailed}}}, time.UTC),
		"quiet, not now":    newSpendFilter([]Rule{{Pane: "*", Quiet: "22:00-07:00"}}, time.UTC),
		"level only, no on": newSpendFilter([]Rule{{Pane: "*", CostOverLevel: 90}}, time.UTC),
	} {
		for _, lv := range []int{75, 90, 100} {
			if got := f.Offer(t0, spendAt("p1", "build-cli", lv)); !sameInts(spendLevels(got), []int{lv}) {
				t.Errorf("%s at %d%%: sent %v, want [%d]", name, lv, spendLevels(got), lv)
			}
		}
		if got := f.Due(t0.Add(24 * time.Hour)); len(got) != 0 {
			t.Errorf("%s: due %v, want nothing held", name, spendLevels(got))
		}
	}
}

func TestRunAppliesCostOverRuleToSpendAlerts(t *testing.T) {
	f := &fakeSession{}
	a := &recordSink{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = Run(ctx, f, Options{Session: "work", After: time.Minute, Cooldown: time.Hour,
			Spend: true, SpendLevels: []int{75, 90, 100}, Tick: 20 * time.Millisecond, Sinks: []Sink{a},
			Rules: []Rule{{Pane: "build-*", On: []string{TriggerCostOver}, CostOverLevel: 90}}, Location: time.UTC})
	}()
	waitFor(t, "layout subscription", func() bool { return f.fn(msg.T("ws", "layoutDirty")) != nil })
	waitFor(t, "the first look", func() bool { return f.looks() >= 1 })
	before := f.looks()
	f.set(tabWith("t1",
		domain.PaneSnapshot{ID: "p1", GivenName: "build-cli", Meta: map[string]string{}},
		domain.PaneSnapshot{ID: "p2", GivenName: "chat", Meta: map[string]string{}}))
	waitFor(t, "a look at the new layout", func() bool { return f.looks() > before })

	spend := f.fn(msg.UsageSpendAlertSubject())
	if spend == nil {
		t.Fatalf("no subscription to %s", msg.UsageSpendAlertSubject())
	}
	today := time.Now().UTC().Format("2006-01-02")
	spend(&msg.MsgUsageSpendAlert{Day: today, PaneID: "p1", Scope: msg.UsageScopePane, Level: 75, Spent: 760, Ceiling: 1000})
	spend(&msg.MsgUsageSpendAlert{Day: today, PaneID: "p2", Scope: msg.UsageScopePane, Level: 75, Spent: 760, Ceiling: 1000})
	spend(&msg.MsgUsageSpendAlert{Day: today, PaneID: "p1", Scope: msg.UsageScopePane, Level: 90, Spent: 910, Ceiling: 1000})
	waitFor(t, "two alerts", func() bool { return len(a.alerts()) >= 2 })
	time.Sleep(200 * time.Millisecond) // a third (build-cli 75 %) would have arrived by now
	got := map[string]bool{}
	for _, x := range a.alerts() {
		got[x.PaneName+"@"+strconv.Itoa(x.Level)] = true
	}
	if len(a.alerts()) != 2 || !got["chat@75"] || !got["build-cli@90"] {
		t.Fatalf("sent %v, want chat@75 and build-cli@90 only (build-* has cost_over:90)", got)
	}
}
