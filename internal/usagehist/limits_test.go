// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"path/filepath"
	"testing"
	"time"
)

func codexLimits(ts string, rl map[string]any) string {
	return codexLine(ts, "event_msg", map[string]any{"type": "token_count", "info": nil, "rate_limits": rl})
}

// Codex writes its subscription windows into the rollout's token_count
// events; the newest snapshot of each window across all rollouts is kept.
func TestCodexRateLimitsNewestSnapshotPerWindow(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "2026", "11", "21", "rollout-a.jsonl"),
		codexLimits("2026-11-21T10:00:00Z", map[string]any{
			"primary":   map[string]any{"used_percent": 40.0, "window_minutes": 300, "resets_in_seconds": 3600},
			"secondary": map[string]any{"used_percent": 12.5, "window_minutes": 10080, "resets_at": 1764000000},
		}),
	)
	writeFile(t, filepath.Join(dir, "2026", "11", "22", "rollout-b.jsonl"),
		codexLimits("2026-11-22T11:00:00Z", map[string]any{
			"primary": map[string]any{"used_percent": 75.0, "window_minutes": 300, "resets_in_seconds": 600},
		}),
	)
	s, err := Read(opts(t, "", dir, 7))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Limits) != 2 {
		t.Fatalf("limits = %+v, want primary + secondary", s.Limits)
	}
	p, w := s.Limits[0], s.Limits[1]
	if p.Harness != HarnessCodex || p.Window != "primary" || p.UsedPercent != 75 || p.WindowMinutes != 300 {
		t.Fatalf("primary = %+v, want the newest (75 %%)", p)
	}
	if want := time.Date(2026, 11, 22, 11, 10, 0, 0, time.UTC); !p.ResetsAt.Equal(want) || !p.ObservedAt.Equal(time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("primary reset %v observed %v, want %v", p.ResetsAt, p.ObservedAt, want)
	}
	if w.Window != "secondary" || w.UsedPercent != 12.5 || !w.ResetsAt.Equal(time.Unix(1764000000, 0)) {
		t.Fatalf("secondary = %+v", w)
	}
}

// A used percent outside 0..100 is not a reading.
func TestCodexRateLimitOutOfRangeIsDropped(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "2026", "11", "21", "r.jsonl"),
		codexLimits("2026-11-21T10:00:00Z", map[string]any{"primary": map[string]any{"used_percent": 400.0, "window_minutes": 300}}))
	s, err := Read(opts(t, "", dir, 7))
	if err != nil || len(s.Limits) != 0 {
		t.Fatalf("limits %+v err %v, want none", s.Limits, err)
	}
}
