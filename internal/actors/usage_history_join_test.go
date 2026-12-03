// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// H-3 in ##cost history: the harness rows plus this session's ledger rows,
// claude/codex proxy rows shown only as "proxy saw".
func TestCostHistoryJoinsTheLedger(t *testing.T) {
	orig := readUsageHistory
	t.Cleanup(func() { readUsageHistory = orig })
	readUsageHistory = func(o usagehist.Options) (usagehist.Scan, error) {
		return usagehist.Scan{From: "2026-11-20", To: "2026-11-22", Rows: []usagehist.Row{
			{Day: "2026-11-22", Harness: "claude", Model: "claude-opus-5-5", Workspace: "/w/app", In: 100, Out: 10, Replies: 2, CostKnown: true},
		}}, nil
	}
	ledger := []usagehist.LedgerDay{
		{Day: "2026-11-22", Source: "proxy", Harness: "claude", In: 100, Out: 10, Calls: 2},
		{Day: "2026-11-22", Source: "proxy", Harness: "aider", In: 40, Calls: 1},
	}
	out := costHistoryResult(usagehist.Options{Days: 30}, "model", "", ledger, "/w/app", time.Now())
	if !strings.Contains(out, "aider") || !strings.Contains(out, "proxy saw") {
		t.Fatalf("##cost history did not join the ledger:\n%s", out)
	}
}

// ##upstream status says whether history uploads (design 096 T-1, UH-5).
func TestUsageHistoryUploadLine(t *testing.T) {
	for _, tc := range []struct {
		governance, uploading bool
		want                  string
	}{
		{false, false, "off (upstream.governance is off)"},
		{true, false, "off (the workspace admin's history setting is off)"},
		{true, true, "on: day totals per model; never paths, workspace names or text"},
	} {
		if got := usageHistoryUploadLine(tc.governance, tc.uploading); got != tc.want {
			t.Fatalf("governance=%v uploading=%v: %q, want %q", tc.governance, tc.uploading, got, tc.want)
		}
	}
}
