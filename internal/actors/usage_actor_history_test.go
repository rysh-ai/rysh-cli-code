// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// H-3 (design 096): the ledger keeps each day's usage by source and harness, so
// the history can add rysh's own seats and other CLIs and leave out the proxy
// rows of claude and codex panes (the harness reader counts those).

func newHistoryUsageActor() *UsageActor {
	return NewUsageActor("t", nil, nil)
}

func findLedgerDay(rows []msg.UsageLedgerDay, source, harness string) *msg.UsageLedgerDay {
	for i := range rows {
		if rows[i].Source == source && rows[i].Harness == harness {
			return &rows[i]
		}
	}
	return nil
}

func TestLedgerDaysBySourceAndHarness(t *testing.T) {
	u := newHistoryUsageActor()
	now := time.Now().UTC()
	u.setPaneLabels(&msg.MsgUsagePaneLabels{PaneID: "p-aider", Agent: "aider"})
	u.ingest(&msg.MsgUsageRecord{PaneID: "p-aider", Provider: "openai", Source: msg.UsageSourceProxy, InTokens: 40, OutTokens: 4, CostMicroUSD: 90, TS: now})
	u.ingest(&msg.MsgUsageRecord{PaneID: "p-aider", Provider: "openai", Source: msg.UsageSourceProxy, InTokens: 10, TS: now})
	// An unlabeled pane behind the anthropic dialect is a claude pane (the
	// default rysh pane agent, as ansaPaneAgent resolves it).
	u.ingest(&msg.MsgUsageRecord{PaneID: "p-shell", Provider: "anthropic", Source: msg.UsageSourceProxy, InTokens: 7, TS: now})
	u.ingest(&msg.MsgUsageRecord{PaneID: "planner", AgentName: "planner", Provider: "anthropic", Source: msg.UsageSourceAgent, OutTokens: 3, TS: now})
	u.ingest(&msg.MsgUsageRecord{PaneID: "old", Provider: "openai", Source: msg.UsageSourceProxy, InTokens: 1, TS: now.AddDate(0, 0, -40)})

	rows := u.ledgerDays(30)
	if r := findLedgerDay(rows, msg.UsageSourceProxy, "aider"); r == nil || r.In != 50 || r.Out != 4 || r.Calls != 2 || r.CostMicroUSD != 90 {
		t.Fatalf("aider row = %+v", r)
	}
	if r := findLedgerDay(rows, msg.UsageSourceProxy, "claude"); r == nil || r.In != 7 {
		t.Fatalf("unlabeled anthropic proxy row = %+v, want harness claude", r)
	}
	if r := findLedgerDay(rows, msg.UsageSourceAgent, "planner"); r == nil || r.Out != 3 {
		t.Fatalf("agent row = %+v", r)
	}
	for _, r := range rows {
		if r.Day < now.AddDate(0, 0, -29).Format("2006-01-02") {
			t.Fatalf("row outside the 30-day window: %+v", r)
		}
	}
}

func TestLedgerDaysSurviveARestore(t *testing.T) {
	u := newHistoryUsageActor()
	day := time.Now().UTC().Format("2006-01-02")
	key := harnessAggKVKey(day, "proxy", "aider")
	if !strings.HasPrefix(key, "harnessagg/"+day+"/") {
		t.Fatalf("kv key %q", key)
	}
	restoreEncodedAgg(u.byDayHarness, strings.TrimPrefix(key, "harnessagg/"), []byte(`{"in":5,"calls":1}`))
	if r := findLedgerDay(u.ledgerDays(7), "proxy", "aider"); r == nil || r.In != 5 {
		t.Fatalf("restored row = %+v", r)
	}
}
