// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// T3-6: one scan feeds both the day totals and the limit readings of a
// history batch, so the transcripts are read once per upload.
func TestUsageHistoryFeedReadsOnceForDaysAndLimits(t *testing.T) {
	origRead, origOpts, origLedger := readUsageHistory, usageHistoryOptions, readLedgerDays
	t.Cleanup(func() { readUsageHistory, usageHistoryOptions, readLedgerDays = origRead, origOpts, origLedger })
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	reads := 0
	usageHistoryOptions = func() usagehist.Options { return usagehist.Options{} }
	readLedgerDays = func(*msg.NATSPublisher, int) []usagehist.LedgerDay { return nil }
	readUsageHistory = func(o usagehist.Options) (usagehist.Scan, error) {
		reads++
		return usagehist.Scan{From: "2026-11-20", To: "2026-11-26",
			Rows:   []usagehist.Row{{Day: "2026-11-26", Harness: "opencode", Model: "kimi-k2", Workspace: "/w/x", In: 5, Replies: 1}},
			Limits: []usagehist.Limit{{Harness: "codex", Window: "primary", WindowMinutes: 300, UsedPercent: 61, ResetsAt: at.Add(time.Hour), ObservedAt: at}},
		}, nil
	}
	days, limits, _ := usageHistoryFeed(nil, "/w/x")
	if l := limits(); l != nil {
		t.Fatalf("limits before any scan = %+v, want none", l)
	}
	md := days(7)
	l := limits()
	if reads != 1 || len(md) != 1 || md[0].Harness != "opencode" {
		t.Fatalf("reads %d days %+v", reads, md)
	}
	if len(l) != 1 || l[0].Harness != "codex" || l[0].UsedPercent != 61 || !l[0].ObservedAt.Equal(at) || !l[0].ResetsAt.Equal(at.Add(time.Hour)) {
		t.Fatalf("limits = %+v", l)
	}
}

// TEAM-INSIGHTS: the same scan gives the agent-active seconds per day, as
// wire rows; nothing before a scan, and no second read.
func TestUsageHistoryFeedCarriesActivityFromTheSameScan(t *testing.T) {
	origRead, origOpts, origLedger := readUsageHistory, usageHistoryOptions, readLedgerDays
	t.Cleanup(func() { readUsageHistory, usageHistoryOptions, readLedgerDays = origRead, origOpts, origLedger })
	reads := 0
	usageHistoryOptions = func() usagehist.Options { return usagehist.Options{} }
	readLedgerDays = func(*msg.NATSPublisher, int) []usagehist.LedgerDay { return nil }
	readUsageHistory = func(o usagehist.Options) (usagehist.Scan, error) {
		reads++
		return usagehist.Scan{Activity: []usagehist.ActivityDay{{Day: "2026-11-25", Seconds: 600}, {Day: "2026-11-26", Seconds: 300}}}, nil
	}
	days, _, activity := usageHistoryFeed(nil, "/w/x")
	if a := activity(7); a != nil {
		t.Fatalf("activity before any scan = %+v, want none", a)
	}
	days(7)
	a := activity(7)
	if reads != 1 || len(a) != 2 || a[0].Date != "2026-11-25" || a[0].ActiveSeconds != 600 || a[1].Date != "2026-11-26" || a[1].ActiveSeconds != 300 {
		t.Fatalf("reads %d activity %+v", reads, a)
	}
}
