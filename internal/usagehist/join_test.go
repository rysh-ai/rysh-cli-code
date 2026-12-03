// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"strings"
	"testing"
)

// H-3 (design 096): the total is the harness rows plus the ledger rows that are
// not a claude or codex pane's proxy rows. Those are shown as "proxy saw" only,
// because the harness reader already counted the same replies.

func ledgerScan() Scan {
	return Scan{From: "2026-11-20", To: "2026-11-22", Rows: []Row{
		{Day: "2026-11-22", Harness: "claude", Model: "claude-opus-5-5", Workspace: "/w/app", In: 100, Out: 10, Replies: 2, CostMicroUSD: 500, CostKnown: true},
	}}
}

func TestJoinCountsAClaudeProxyRowOnce(t *testing.T) {
	got := Join(ledgerScan(), []LedgerDay{
		{Day: "2026-11-22", Source: "proxy", Harness: "claude", In: 100, Out: 10, Calls: 2, CostMicroUSD: 500, CostKnown: true},
		{Day: "2026-11-22", Source: "proxy", Harness: "codex", In: 7, Calls: 1},
	}, "/w/app")
	if len(got.Rows) != 1 {
		t.Fatalf("rows = %+v, want only the harness row (claude/codex proxy rows are not added)", got.Rows)
	}
	if len(got.ProxySaw) != 2 || got.ProxySaw[0].Model != LedgerModel {
		t.Fatalf("proxy saw = %+v, want both proxy rows with model %s", got.ProxySaw, LedgerModel)
	}
}

func TestJoinAddsOtherCLIsAndRyshSeats(t *testing.T) {
	got := Join(ledgerScan(), []LedgerDay{
		{Day: "2026-11-21", Source: "proxy", Harness: "aider", In: 40, Out: 4, Calls: 3, CostMicroUSD: 90, CostKnown: true},
		{Day: "2026-11-22", Source: "agent", Harness: "planner", In: 5, Calls: 1},
		{Day: "2026-11-22", Source: "eval", Harness: "judge", Out: 6, Calls: 1},
	}, "/w/app")
	if len(got.Rows) != 4 || len(got.ProxySaw) != 0 {
		t.Fatalf("rows %d proxy saw %d, want 4 and 0: %+v", len(got.Rows), len(got.ProxySaw), got.Rows)
	}
	var aider Row
	for _, r := range got.Rows {
		if r.Harness == "aider" {
			aider = r
		}
	}
	if aider.Model != LedgerModel || aider.Replies != 3 || aider.CostMicroUSD != 90 || aider.Workspace != "/w/app" || aider.Day != "2026-11-21" {
		t.Fatalf("aider row = %+v", aider)
	}
	if got.Rows[0].Day != "2026-11-21" {
		t.Fatalf("rows not sorted by day: %+v", got.Rows)
	}
}

func TestJoinKeepsOnlyTheWindow(t *testing.T) {
	got := Join(ledgerScan(), []LedgerDay{
		{Day: "2026-11-19", Source: "proxy", Harness: "aider", In: 1, Calls: 1},
		{Day: "2026-11-23", Source: "agent", Harness: "x", In: 1, Calls: 1},
	}, "/w/app")
	if len(got.Rows) != 1 {
		t.Fatalf("rows = %+v, want days outside %s..%s left out", got.Rows, got.From, got.To)
	}
}

func TestTableShowsProxySawAsACrossCheck(t *testing.T) {
	s := Join(ledgerScan(), []LedgerDay{
		{Day: "2026-11-22", Source: "proxy", Harness: "claude", In: 100, Out: 10, Calls: 2, CostMicroUSD: 500, CostKnown: true},
		{Day: "2026-11-22", Source: "proxy", Harness: "aider", In: 40, Calls: 1},
	}, "/w/app")
	var b strings.Builder
	if err := WriteTable(&b, s, "model"); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.Contains(out, "aider") || !strings.Contains(out, LedgerModel) {
		t.Fatalf("table lacks the ledger row:\n%s", out)
	}
	if !strings.Contains(out, "proxy saw") || !strings.Contains(out, "110 tokens") {
		t.Fatalf("table lacks the proxy saw cross-check (110 tokens):\n%s", out)
	}
}
