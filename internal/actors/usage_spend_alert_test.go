// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SPEND-ALERT: one alert per level per UTC day, for each ceiling a call
// counts against.

var spendDay = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func newSpendActor(t *testing.T) (*UsageActor, *[]*msg.MsgUsageSpendAlert) {
	t.Helper()
	u := NewUsageActor("s", nil, nil)
	u.meterSend = func(string, string, string) {}
	u.meterSchedule = func(time.Duration, func()) {}
	got := &[]*msg.MsgUsageSpendAlert{}
	u.spendSend = func(a *msg.MsgUsageSpendAlert) { *got = append(*got, a) }
	u.SetSpendLevels(defaultSpendLevels)
	return u, got
}

// spendRec is a call of tokens input tokens costing cost micro-USD.
func spendRec(pane, tenant string, tokens int, cost int64, ts time.Time) *msg.MsgUsageRecord {
	return &msg.MsgUsageRecord{PaneID: pane, Tenant: tenant, Model: "claude-opus-5-5", InTokens: tokens, CostMicroUSD: cost, TS: ts}
}

func alertLine(a *msg.MsgUsageSpendAlert) string {
	return fmt.Sprintf("%s %s %s/%s %d%% %d/%d", a.Day, a.Scope, a.PaneID, a.Tenant, a.Level, a.Spent, a.Ceiling)
}

func alertLines(got []*msg.MsgUsageSpendAlert) string {
	var s []string
	for _, a := range got {
		s = append(s, alertLine(a))
	}
	return strings.Join(s, "; ")
}

func TestSpendAlertFiresOncePerThreshold(t *testing.T) {
	u, got := newSpendActor(t)
	u.ceilings["p1"] = 1000
	for _, n := range []int{500, 260, 10, 150, 100, 50} { // 50, 76, 77, 92, 102, 107 %
		u.ingest(spendRec("p1", "", n, 1, spendDay))
	}
	want := "2026-12-03 pane p1/ 75% 760/1000; 2026-12-03 pane p1/ 90% 920/1000; 2026-12-03 pane p1/ 100% 1020/1000"
	if s := alertLines(*got); s != want {
		t.Fatalf("alerts:\n got %s\nwant %s", s, want)
	}
}

func TestSpendAlertResetsNextPeriod(t *testing.T) {
	u, got := newSpendActor(t)
	u.ceilings["p1"] = 1000
	u.ingest(spendRec("p1", "", 800, 1, spendDay))
	next := spendDay.AddDate(0, 0, 1)
	u.ingest(spendRec("p1", "", 100, 1, next))
	u.ingest(spendRec("p1", "", 700, 1, next))
	want := "2026-12-03 pane p1/ 75% 800/1000; 2026-12-04 pane p1/ 75% 800/1000"
	if s := alertLines(*got); s != want {
		t.Fatalf("alerts:\n got %s\nwant %s", s, want)
	}
}

// A jump past several levels (a big call, or a ceiling lowered below the
// spend) is one alert at the highest level, not a storm.
func TestSpendAlertJumpIsOneAlertAtTheHighestLevel(t *testing.T) {
	u, got := newSpendActor(t)
	u.ceilings["p1"] = 1000
	u.ingest(spendRec("p1", "", 950, 1, spendDay))
	u.ingest(spendRec("p1", "", 10, 1, spendDay))
	want := "2026-12-03 pane p1/ 90% 950/1000"
	if s := alertLines(*got); s != want {
		t.Fatalf("alerts:\n got %s\nwant %s", s, want)
	}
}

func TestSpendAlertCoversTheUSDAndTenantCeilings(t *testing.T) {
	u, got := newSpendActor(t)
	u.usdCeilings["p1"] = 10_000
	u.tenantCeilings["acme"] = 1000
	u.ingest(spendRec("p1", "", 10, 8_000, spendDay))  // 80 % of the pane's USD ceiling
	u.ingest(spendRec("p2", "acme", 920, 1, spendDay)) // 92 % of acme's tokens
	want := "2026-12-03 pane_usd p1/ 75% 8000/10000; 2026-12-03 tenant p2/acme 90% 920/1000"
	if s := alertLines(*got); s != want {
		t.Fatalf("alerts:\n got %s\nwant %s", s, want)
	}
}

// A changed ceiling starts the day's levels over: the alerts are about the
// budget the pane has now.
func TestSpendAlertStartsOverWhenTheCeilingChanges(t *testing.T) {
	u, got := newSpendActor(t)
	u.ceilings["p1"] = 1000
	u.ingest(spendRec("p1", "", 800, 1, spendDay))
	u.applyBudgetSet(&msg.MsgUsageBudgetSet{PaneID: "p1", CeilingTokens: 2000})
	u.ingest(spendRec("p1", "", 800, 1, spendDay)) // 1600 = 80 % of 2000
	want := "2026-12-03 pane p1/ 75% 800/1000; 2026-12-03 pane p1/ 75% 1600/2000"
	if s := alertLines(*got); s != want {
		t.Fatalf("alerts:\n got %s\nwant %s", s, want)
	}
}

func TestSpendAlertLevelsComeFromTheConfigAndNoneIsOff(t *testing.T) {
	u, got := newSpendActor(t)
	u.SetSpendLevels([]int{50})
	u.ceilings["p1"] = 1000
	u.ingest(spendRec("p1", "", 950, 1, spendDay))
	if s, want := alertLines(*got), "2026-12-03 pane p1/ 50% 950/1000"; s != want {
		t.Fatalf("levels [50]:\n got %s\nwant %s", s, want)
	}

	off, offGot := newSpendActor(t)
	off.SetSpendLevels(nil)
	off.ceilings["p1"] = 1000
	off.ingest(spendRec("p1", "", 2000, 1, spendDay))
	if len(*offGot) != 0 {
		t.Fatalf("alerts with no levels: %s", alertLines(*offGot))
	}
}

// No ceiling, no alert: a percentage of nothing is not a number to send.
func TestSpendAlertNeedsACeiling(t *testing.T) {
	u, got := newSpendActor(t)
	u.ingest(spendRec("p1", "acme", 1_000_000, 1_000_000, spendDay))
	if len(*got) != 0 {
		t.Fatalf("alerts without a ceiling: %s", alertLines(*got))
	}
}

// security-lead-rysh-code 15461 LOW-1: setting the same ceiling again is not a
// new budget, so the day's levels stay alerted.
func TestSpendAlertSameCeilingAgainKeepsTheLevels(t *testing.T) {
	u, got := newSpendActor(t)
	u.ceilings["p1"] = 1000
	u.ingest(spendRec("p1", "", 800, 1, spendDay))
	u.applyBudgetSet(&msg.MsgUsageBudgetSet{PaneID: "p1", CeilingTokens: 1000})
	u.ingest(spendRec("p1", "", 10, 1, spendDay))
	if s, want := alertLines(*got), "2026-12-03 pane p1/ 75% 800/1000"; s != want {
		t.Fatalf("alerts:\n got %s\nwant %s", s, want)
	}
}
