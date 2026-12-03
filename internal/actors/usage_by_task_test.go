// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"encoding/csv"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/usage"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// CF (R19): cost per agent and per task. The ledger labels each record from
// its pane (MsgUsagePaneLabels: agent.kind, task meta else Claude session),
// unless the producer named them. by-agent and by-task are second indexes:
// they never add to the session total. Every figure equals the sum of
// usage.CostMicroUSD over its records.

type cfRec struct {
	pane, agent, task, model string
	in, out, cr, cw          int
}

func cfFixture(t *testing.T) (*UsageActor, []cfRec) {
	t.Helper()
	u := newTestUsageActor()
	recs := []cfRec{
		{"pane-a", "", "", "claude-sonnet-4-6", 12000, 800, 30000, 2000},
		{"pane-a", "", "", "claude-sonnet-4-6", 4000, 300, 0, 0},
		{"pane-b", "", "", "gpt-4o", 9000, 1200, 0, 0},
		{"pane-b", "", "", "claude-opus-4-8", 1000, 100, 0, 0},
		{"pane-c", "named-bot", "nightly", "claude-haiku-4-5", 5000, 500, 0, 0}, // the producer named both
		{"pane-d", "", "", "mystery-llm", 700, 70, 0, 0},                        // unlabelled, unpriced
	}
	u.setPaneLabels(&msg.MsgUsagePaneLabels{PaneID: "pane-a", Agent: "claude", Task: "fix-login"})
	u.setPaneLabels(&msg.MsgUsagePaneLabels{PaneID: "pane-b", Agent: "codex", Task: "fix-login"})
	u.setPaneLabels(&msg.MsgUsagePaneLabels{PaneID: "pane-c", Agent: "claude", Task: "ignored"}) // record's own names win
	now := time.Now()
	for _, r := range recs {
		u.ingest(&msg.MsgUsageRecord{PaneID: r.pane, AgentName: r.agent, Task: r.task, Model: r.model,
			InTokens: r.in, OutTokens: r.out, CacheRead: r.cr, CacheWrite: r.cw, TS: now})
	}
	return u, recs
}

// want sums usage.CostMicroUSD over the records grouped by key.
func want(recs []cfRec, key func(cfRec) string) map[string]int64 {
	out := map[string]int64{}
	for _, r := range recs {
		k := key(r)
		if k == "" {
			continue
		}
		c, _ := usage.CostMicroUSD(r.model, r.in, r.out, r.cr, r.cw)
		out[k] += c
	}
	return out
}

func byKey(aggs []msg.UsageAgg) map[string]msg.UsageAgg {
	m := map[string]msg.UsageAgg{}
	for _, a := range aggs {
		m[a.Key] = a
	}
	return m
}

func TestUsageCostPerAgentAndTaskMatchesThePricingTable(t *testing.T) {
	u, recs := cfFixture(t)
	labels := map[string][2]string{"pane-a": {"claude", "fix-login"}, "pane-b": {"codex", "fix-login"}}
	agentOf := func(r cfRec) string {
		if r.agent != "" {
			return r.agent
		}
		return labels[r.pane][0]
	}
	taskOf := func(r cfRec) string {
		if r.task != "" {
			return r.task
		}
		return labels[r.pane][1]
	}
	snap := u.snapshot("today")
	for name, c := range map[string]struct {
		got  []msg.UsageAgg
		want map[string]int64
	}{
		"pane":  {snap.ByPane, want(recs, func(r cfRec) string { return r.pane })},
		"agent": {snap.ByAgent, want(recs, agentOf)},
		"task":  {snap.ByTask, want(recs, taskOf)},
	} {
		got := byKey(c.got)
		if len(got) != len(c.want) {
			t.Errorf("%s keys = %v, want %v", name, got, c.want)
		}
		for k, w := range c.want {
			if got[k].CostMicroUSD != w {
				t.Errorf("%s %q cost = %d, want %d (usage.CostMicroUSD)", name, k, got[k].CostMicroUSD, w)
			}
		}
	}
	// Second indexes never add to the total: the session total is by-pane only.
	var total int64
	for _, w := range want(recs, func(r cfRec) string { return r.pane }) {
		total += w
	}
	if snap.SessionCostMicroUSD != total {
		t.Errorf("session cost = %d, want %d", snap.SessionCostMicroUSD, total)
	}
	if a := byKey(snap.ByAgent); a["named-bot"].Calls != 1 || a["claude"].Calls != 2 {
		t.Errorf("a producer's own agent name wins over the pane label: %v", a)
	}
	if !byKey(snap.ByPane)["pane-d"].UnknownCost {
		t.Error("unpriced model not flagged")
	}
}

func TestUsagePaneLabelsChangeAndClear(t *testing.T) {
	u := newTestUsageActor()
	now := time.Now()
	u.setPaneLabels(&msg.MsgUsagePaneLabels{PaneID: "p", Agent: "claude", Task: "one"})
	u.ingest(&msg.MsgUsageRecord{PaneID: "p", Model: "claude-sonnet-4-6", InTokens: 100, TS: now})
	u.setPaneLabels(&msg.MsgUsagePaneLabels{PaneID: "p", Agent: "claude", Task: "two"})
	u.ingest(&msg.MsgUsageRecord{PaneID: "p", Model: "claude-sonnet-4-6", InTokens: 100, TS: now})
	u.setPaneLabels(&msg.MsgUsagePaneLabels{PaneID: "p"}) // cleared
	if len(u.paneLabels) != 0 {
		t.Fatalf("cleared labels still held: %v (a closed pane would leak an entry)", u.paneLabels)
	}
	u.ingest(&msg.MsgUsageRecord{PaneID: "p", Model: "claude-sonnet-4-6", InTokens: 100, TS: now})
	snap := u.snapshot("today")
	tasks := byKey(snap.ByTask)
	if len(tasks) != 2 || tasks["one"].Calls != 1 || tasks["two"].Calls != 1 {
		t.Fatalf("tasks = %v; a call is charged to the task at its time, none after clearing", tasks)
	}
	if byKey(snap.ByAgent)["claude"].Calls != 2 || byKey(snap.ByPane)["p"].Calls != 3 {
		t.Fatalf("agents %v panes %v", snap.ByAgent, snap.ByPane)
	}
}

func TestUsageCSVMatchesTheSnapshot(t *testing.T) {
	u, _ := cfFixture(t)
	snap := u.snapshot("today")
	var buf bytes.Buffer
	if err := writeUsageCSV(&buf, snap); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rows[0], ",") != "view,key,in_total,calls,in_tokens,out_tokens,cache_read,cache_write,list_cost_usd,unknown_cost" {
		t.Fatalf("header = %v", rows[0])
	}
	views := map[string]map[string]msg.UsageAgg{"pane": byKey(snap.ByPane), "agent": byKey(snap.ByAgent), "task": byKey(snap.ByTask)}
	seen := map[string]int{}
	for _, r := range rows[1:] {
		seen[r[0]]++
		if r[0] == "total" {
			if r[8] != usdString(snap.SessionCostMicroUSD) || r[2] != "false" {
				t.Errorf("total row = %v, want %s and in_total false", r, usdString(snap.SessionCostMicroUSD))
			}
			continue
		}
		// cost-management R1: only pane rows add up to the total; the other
		// views re-count the same calls.
		if (r[2] == "true") != (r[0] == "pane") {
			t.Errorf("row %v: in_total must be true for pane rows only", r)
		}
		a, ok := views[r[0]][r[1]]
		if !ok {
			t.Errorf("row %v not in the snapshot", r)
			continue
		}
		calls, _ := strconv.ParseInt(r[3], 10, 64)
		// list_cost_usd is exact: µUSD with six decimals, no float.
		if calls != a.Calls || r[8] != usdString(a.CostMicroUSD) || r[9] != strconv.FormatBool(a.UnknownCost) {
			t.Errorf("row %v != %+v", r, a)
		}
	}
	if seen["pane"] != len(snap.ByPane) || seen["agent"] != len(snap.ByAgent) || seen["task"] != len(snap.ByTask) || seen["total"] != 1 {
		t.Errorf("rows per view = %v", seen)
	}
	if usdString(1_234_567) != "1.234567" || usdString(5) != "0.000005" || usdString(0) != "0.000000" {
		t.Errorf("usdString: %s %s %s", usdString(1_234_567), usdString(5), usdString(0))
	}
}

// A CSV cell that starts like a formula is neutralised (pane names and task
// labels are user text).
func TestUsageCSVNeutralisesFormulae(t *testing.T) {
	u := newTestUsageActor()
	u.setPaneLabels(&msg.MsgUsagePaneLabels{PaneID: "p", Task: "=HYPERLINK(\"x\")"})
	u.ingest(&msg.MsgUsageRecord{PaneID: "p", Model: "claude-sonnet-4-6", InTokens: 1, TS: time.Now()})
	var buf bytes.Buffer
	if err := writeUsageCSV(&buf, u.snapshot("today")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), ",=HYPERLINK") || !strings.Contains(buf.String(), "'=HYPERLINK") {
		t.Fatalf("formula not neutralised:\n%s", buf.String())
	}
}

func TestCostCSVFileIsWrittenUnderReports(t *testing.T) {
	u, _ := cfFixture(t)
	dir := t.TempDir()
	at := time.Date(2026, 11, 23, 9, 30, 0, 0, time.UTC)
	path, err := writeCostCSVFile(dir, "week", at, u.snapshot("week"))
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(dir, "cost-week-20261123T093000Z.csv") {
		t.Fatalf("path = %s", path)
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(b), "view,key,in_total,calls,") {
		t.Fatalf("file: %v %.40q", err, b)
	}
	if fi, _ := os.Stat(path); wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Errorf("mode = %v, want 0600 (a cost file is the user's own)", fi.Mode().Perm())
	}
}

// G14: a task's cost split by seat (planner/worker/judge). An unknown seat is
// not indexed; the split never adds to the task or the session total.
func TestUsageCostPerTaskSeat(t *testing.T) {
	u := newTestUsageActor()
	now := time.Now()
	recs := []struct {
		seat, model string
		in, out     int
	}{{"planner", "claude-opus-4-8", 2000, 300}, {"worker", "claude-haiku-4-5", 9000, 900}, {"worker", "claude-haiku-4-5", 1000, 100}, {"judge", "claude-sonnet-4-6", 500, 50}, {"boss", "claude-sonnet-4-6", 100, 10}}
	want := map[string]int64{}
	var task int64
	for _, r := range recs {
		u.ingest(&msg.MsgUsageRecord{PaneID: "p", Task: "run-42", Seat: r.seat, Model: r.model, InTokens: r.in, OutTokens: r.out, TS: now})
		c, _ := usage.CostMicroUSD(r.model, r.in, r.out, 0, 0)
		task += c
		if msg.ValidUsageSeat(r.seat) {
			want["run-42/"+r.seat] += c
		}
	}
	snap := u.snapshot("today")
	got := byKey(snap.ByTaskSeat)
	if len(got) != 3 {
		t.Fatalf("seats = %v, want planner, worker, judge (boss is not a seat)", got)
	}
	for k, w := range want {
		if got[k].CostMicroUSD != w || got[k].Label != strings.TrimPrefix(k, "run-42/") {
			t.Errorf("%s = %+v, want cost %d", k, got[k], w)
		}
	}
	if byKey(snap.ByTask)["run-42"].CostMicroUSD != task || snap.SessionCostMicroUSD != task {
		t.Errorf("task %d session %d, want %d (the seat split adds nothing)", byKey(snap.ByTask)["run-42"].CostMicroUSD, snap.SessionCostMicroUSD, task)
	}
	var buf bytes.Buffer
	if err := writeUsageCSV(&buf, snap); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(buf.String(), "\ntask_seat,run-42/"); n != 3 || strings.Contains(buf.String(), "\ntask_seat,run-42/planner,true") {
		t.Errorf("task_seat rows = %d, want 3:\n%s", n, buf.String())
	}
}
