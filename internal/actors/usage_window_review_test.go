// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// USAGE-BAR review cases (security-lead 15459) and the read rate (design 129).

// LOW-1: a window label is [0-9a-z]{1,4} or there is no reading.
func TestCodexWindowLabelAllowList(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	at := func(minutes int64) []usagehist.Limit {
		return []usagehist.Limit{{Harness: usagehist.HarnessCodex, Window: "primary", WindowMinutes: minutes,
			UsedPercent: 50, ResetsAt: now.Add(time.Hour), ObservedAt: now.Add(-time.Minute)}}
	}
	for minutes, want := range map[int64]string{300: "5h", 10080: "wk", 1440: "1d", 90: "90m", 43200: "30d"} {
		w, ok := usageWindowFor("codex", at(minutes), now)
		if !ok || w.Window != want {
			t.Errorf("%d min: window = %q, %v; want %q", minutes, w.Window, ok, want)
		}
	}
	for _, minutes := range []int64{0, -300, 1_000_001, 99_999} { // none, negative, too long to label
		if w, ok := usageWindowFor("codex", at(minutes), now); ok {
			t.Errorf("%d min: got %+v; want no reading", minutes, w)
		}
	}
}

// LOW-2: only the daemon writes usage_limit and its live keys; a ##pane meta
// set or any bus write of them is refused.
func TestUsageLimitKeysRefusedFromBus(t *testing.T) {
	for _, k := range []string{domain.PaneMetaUsageLimit, domain.PaneMetaUsageLimitReset, domain.PaneMetaUsageLimitSince,
		domain.PaneMetaUsageWindowPct, domain.PaneMetaUsageWindow, domain.PaneMetaUsageWindowReset, domain.PaneMetaUsageWindowRead,
		"usage_limit.anything"} {
		if metaKeyReserved(k) == "" {
			t.Errorf("%s is writable from the bus", k)
		}
	}
	// the driver's own choices stay settable through ##limit resume (granted)
	for _, k := range []string{domain.PaneMetaUsageLimitResume, domain.PaneMetaUsageLimitResumeText} {
		if metaKeyReserved(k) == "" {
			t.Errorf("%s lost its ##limit resume reservation", k)
		}
	}
	if metaKeyReserved("usage_limitx") != "" || metaKeyReserved("note") != "" {
		t.Error("an unrelated key became reserved")
	}
}

func TestCodexWindowCacheReadsOncePerMinute(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	reads := 0
	reading := []usagehist.Limit{{Harness: usagehist.HarnessCodex, Window: "primary", WindowMinutes: 300, UsedPercent: 10}}
	var pending []func()
	c := &codexWindowCache{
		read:  func(time.Time) []usagehist.Limit { reads++; return reading },
		start: func(f func()) { pending = append(pending, f) },
	}
	run := func() {
		for _, f := range pending {
			f()
		}
		pending = nil
	}
	c.get(t0)
	if len(pending) != 1 {
		t.Fatalf("first get started %d reads; want 1", len(pending))
	}
	c.get(t0.Add(30 * time.Second)) // the first read is still running
	if len(pending) != 1 {
		t.Fatalf("a second read started while one was running (%d)", len(pending))
	}
	run()
	if got := c.get(t0.Add(40 * time.Second)); len(got) != 1 || reads != 1 {
		t.Fatalf("after the read: got %d limits, %d reads; want 1, 1", len(got), reads)
	}
	if len(pending) != 0 {
		t.Fatal("read again within a minute of the last read")
	}
	c.get(t0.Add(61 * time.Second))
	if len(pending) != 1 {
		t.Fatalf("no fresh read a minute after the last one (%d)", len(pending))
	}
	c.get(t0.Add(3 * time.Minute)) // that read is still running
	if len(pending) != 1 {
		t.Fatalf("a second read started while one was running (%d)", len(pending))
	}
}
