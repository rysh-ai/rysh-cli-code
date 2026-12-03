// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// E6-B: a pane's daily estimated-cost ceiling beside its token ceiling.
func TestUsageActor_USDBudget(t *testing.T) {
	u := newTestUsageActor()
	u.applyBudgetSet(&msg.MsgUsageBudgetSet{PaneID: "p", CeilingTokens: 1_000_000})
	u.applyBudgetSet(&msg.MsgUsageBudgetSet{PaneID: "p", USD: true, CeilingMicroUSD: 5_000})
	if u.ceilings["p"] != 1_000_000 {
		t.Fatalf("a USD set touched the token ceiling: %d", u.ceilings["p"])
	}
	u.ingest(&msg.MsgUsageRecord{PaneID: "p", Model: "claude-opus-5-5", InTokens: 10, OutTokens: 10, CostMicroUSD: 4_000, TS: time.Now()})
	if r := u.checkBudget("p", ""); !r.Ok {
		t.Fatalf("under both ceilings: %+v", r)
	}
	u.ingest(&msg.MsgUsageRecord{PaneID: "p", Model: "claude-opus-5-5", InTokens: 10, OutTokens: 10, CostMicroUSD: 2_000, TS: time.Now()})
	r := u.checkBudget("p", "")
	if r.Ok || r.Scope != msg.UsageScopePaneUSD || r.SpentMicroUSD != 6_000 || r.CeilingMicroUSD != 5_000 {
		t.Fatalf("over the USD ceiling: %+v", r)
	}
	// A token message never clears the USD ceiling, and USD 0 clears only USD.
	u.applyBudgetSet(&msg.MsgUsageBudgetSet{PaneID: "p", CeilingTokens: 0})
	if r := u.checkBudget("p", ""); r.Ok {
		t.Fatalf("clearing tokens cleared USD: %+v", r)
	}
	u.applyBudgetSet(&msg.MsgUsageBudgetSet{PaneID: "p", USD: true})
	if r := u.checkBudget("p", ""); !r.Ok {
		t.Fatalf("USD 0 did not clear: %+v", r)
	}
	// Cleared means gone: no empty ceiling left in ##cost's list.
	if c := u.snapshot("today").Ceilings; len(c) != 0 {
		t.Fatalf("cleared ceilings still listed: %+v", c)
	}
}

func TestUsageActor_TokenCeilingNamedFirstWhenBothBind(t *testing.T) {
	u := newTestUsageActor()
	u.applyBudgetSet(&msg.MsgUsageBudgetSet{PaneID: "p", CeilingTokens: 5})
	u.applyBudgetSet(&msg.MsgUsageBudgetSet{PaneID: "p", USD: true, CeilingMicroUSD: 1})
	u.ingest(&msg.MsgUsageRecord{PaneID: "p", Model: "claude-opus-5-5", InTokens: 10, CostMicroUSD: 10, TS: time.Now()})
	if r := u.checkBudget("p", ""); r.Ok || r.Scope != msg.UsageScopePane {
		t.Fatalf("both over: %+v", r)
	}
}

func TestUsageSnapshotListsUSDCeilings(t *testing.T) {
	u := newTestUsageActor()
	u.applyBudgetSet(&msg.MsgUsageBudgetSet{PaneID: "q", USD: true, CeilingMicroUSD: 2_000_000})
	u.ingest(&msg.MsgUsageRecord{PaneID: "q", Model: "claude-opus-5-5", InTokens: 1, CostMicroUSD: 500_000, TS: time.Now()})
	snap := u.snapshot("today")
	if len(snap.Ceilings) != 1 || snap.Ceilings[0].CeilingMicroUSD != 2_000_000 || snap.Ceilings[0].SpentMicroUSD != 500_000 {
		t.Fatalf("ceilings = %+v", snap.Ceilings)
	}
}

func TestMeterShowsUSDBudget(t *testing.T) {
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	u, sink := newMeterActor(t, &now)
	u.applyBudgetSet(&msg.MsgUsageBudgetSet{PaneID: "p1", USD: true, CeilingMicroUSD: 6_000})
	u.ingest(rec("p1", "claude-opus-5-5", 10, 0, 0, now)) // CostMicroUSD 1500
	for _, want := range []string{"p1 meter.budget_micro_usd=6000", "p1 meter.budget_usd_pct=25"} {
		if !sink.has(want) {
			t.Errorf("missing %q in %v", want, sink.sent)
		}
	}
}

func TestParseUSDBudget(t *testing.T) {
	for in, want := range map[string]int64{"$5": 5_000_000, "$0.50": 500_000, "$0": 0, "$12.345678": 12_345_678} {
		got, ok, err := parseUSDBudget(in)
		if err != nil || !ok || got != want {
			t.Errorf("parseUSDBudget(%q) = %d, %v, %v; want %d", in, got, ok, err, want)
		}
	}
	if _, ok, _ := parseUSDBudget("500k"); ok {
		t.Error("a token count was read as dollars")
	}
	for _, bad := range []string{"$", "$-1", "$abc", "$1e9", "$0.0000001"} {
		if _, _, err := parseUSDBudget(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCostListShowsUSDBudget(t *testing.T) {
	var out strings.Builder
	writeCeilingLines(&out, []msg.UsageCeiling{{PaneID: "pane-1234567890", CeilingMicroUSD: 2_000_000, SpentMicroUSD: 500_000}})
	if s := out.String(); !strings.Contains(s, "$0.50 / $2.00 (25%)") {
		t.Errorf("cost line = %q", s)
	}
}
