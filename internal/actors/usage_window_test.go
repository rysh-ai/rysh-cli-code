// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strconv"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// USAGE-BAR (design 129): a codex pane's subscription window reading reaches
// its live meta before any hit, is never a hit, and is dropped on restart.

// No test reads the real Codex records ($CODEX_HOME or ~/.codex): a codex pane's
// watcher in any test of this package gets no readings.
func init() { codexWindows.read = func(time.Time) []usagehist.Limit { return nil } }

var windowKeys = []string{domain.PaneMetaUsageWindowPct, domain.PaneMetaUsageWindow,
	domain.PaneMetaUsageWindowReset, domain.PaneMetaUsageWindowRead}

func TestCodexWindowReadingReachesPaneMeta(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	read := now.Add(-2 * time.Minute)
	limits := []usagehist.Limit{
		{Harness: usagehist.HarnessCodex, Window: "primary", WindowMinutes: 300, UsedPercent: 40.4, ResetsAt: now.Add(2 * time.Hour), ObservedAt: read},
		{Harness: usagehist.HarnessCodex, Window: "secondary", WindowMinutes: 10080, UsedPercent: 85.6, ResetsAt: now.Add(72 * time.Hour), ObservedAt: read},
		// another harness's reading never reaches a codex pane
		{Harness: usagehist.HarnessClaude, Window: "primary", WindowMinutes: 300, UsedPercent: 99, ResetsAt: now.Add(time.Hour), ObservedAt: read},
	}
	w, ok := usageWindowFor("codex", limits, now)
	if !ok {
		t.Fatal("no reading for a codex pane with a fresh Codex reading")
	}
	if w.Pct != 86 || w.Window != "wk" || !w.ResetAt.Equal(limits[1].ResetsAt) || !w.ReadAt.Equal(read) {
		t.Fatalf("window = %+v; want the fullest one (wk 86%%)", w)
	}

	p := &PaneActor{id: "window-pane"}
	p.applyUsageWindow(w)
	m := p.withAttentionMeta(nil)
	want := map[string]string{
		domain.PaneMetaUsageWindowPct:   "86",
		domain.PaneMetaUsageWindow:      "wk",
		domain.PaneMetaUsageWindowReset: strconv.FormatInt(limits[1].ResetsAt.UnixMilli(), 10),
		domain.PaneMetaUsageWindowRead:  strconv.FormatInt(read.UnixMilli(), 10),
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("meta[%s] = %q; want %q", k, m[k], v)
		}
	}
	if m[domain.PaneMetaUsageLimit] != "" {
		t.Error("a reading set usage_limit: a reading is not a hit")
	}
	if _, ok := domain.PaneNeedsYou(m); ok {
		t.Error("a reading must not ask for you")
	}

	restored := withoutAttentionMeta(m)
	for _, k := range windowKeys {
		if restored[k] != "" {
			t.Errorf("restored meta keeps live key %s", k)
		}
	}
	p.applyUsageWindow(usageWindow{})
	m = p.withAttentionMeta(nil)
	for _, k := range windowKeys {
		if m[k] != "" {
			t.Errorf("cleared reading still in meta: %s", k)
		}
	}
}

func TestCodexWindowShortWindowLabel(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	limits := []usagehist.Limit{
		{Harness: usagehist.HarnessCodex, Window: "primary", WindowMinutes: 300, UsedPercent: 91.2, ResetsAt: now.Add(time.Hour), ObservedAt: now.Add(-time.Minute)},
		{Harness: usagehist.HarnessCodex, Window: "secondary", WindowMinutes: 10080, UsedPercent: 30, ResetsAt: now.Add(72 * time.Hour), ObservedAt: now.Add(-time.Minute)},
	}
	w, ok := usageWindowFor("codex", limits, now)
	if !ok || w.Pct != 91 || w.Window != "5h" {
		t.Fatalf("window = %+v, %v; want 5h 91%%", w, ok)
	}
}

func TestCodexWindowNoGuess(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	fresh := usagehist.Limit{Harness: usagehist.HarnessCodex, Window: "primary", WindowMinutes: 300, UsedPercent: 50, ResetsAt: now.Add(time.Hour), ObservedAt: now.Add(-time.Minute)}
	stale := fresh
	stale.ResetsAt = now.Add(-time.Minute)
	rolled := fresh
	rolled.ObservedAt = now.Add(-6 * time.Hour) // older than its 5 h window
	noReset := fresh
	noReset.ResetsAt = time.Time{}
	cases := map[string]struct {
		program string
		limits  []usagehist.Limit
	}{
		"claude pane":         {"claude", []usagehist.Limit{fresh}},
		"gemini pane":         {"gemini", []usagehist.Limit{fresh}},
		"no program":          {"", []usagehist.Limit{fresh}},
		"no reading":          {"codex", nil},
		"reset passed":        {"codex", []usagehist.Limit{stale}},
		"older than a window": {"codex", []usagehist.Limit{rolled}},
		"reset unknown":       {"codex", []usagehist.Limit{noReset}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if w, ok := usageWindowFor(c.program, c.limits, now); ok {
				t.Fatalf("got %+v; want no reading", w)
			}
		})
	}
	// Vacuity guard: the fresh reading alone does give a window.
	if _, ok := usageWindowFor("codex", []usagehist.Limit{fresh}, now); !ok {
		t.Fatal("the fresh reading gives no window; the cases above prove nothing")
	}
}

func TestUsageWindowKeysAreLiveOnly(t *testing.T) {
	for _, k := range windowKeys {
		if !domain.IsUsageLimitLiveKey(k) {
			t.Errorf("%s is not live-only: a reading from before a restart would persist", k)
		}
	}
	for _, k := range []string{domain.PaneMetaUsageLimitResume, domain.PaneMetaUsageLimitResumeText} {
		if domain.IsUsageLimitLiveKey(k) {
			t.Errorf("%s is the driver's choice and must persist", k)
		}
	}
}
