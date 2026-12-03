// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"fmt"
	"io"
	"sort"
	"text/tabwriter"
	"time"
)

// Limit is the newest reading of one subscription window a harness wrote
// into its own records (Codex: the rate_limits of its token_count events).
// It is a usage figure only: no account, key or text.
type Limit struct {
	Harness       string    `json:"harness"`
	Window        string    `json:"window"` // "primary" (the short window), "secondary" (the weekly one)
	WindowMinutes int64     `json:"window_minutes,omitempty"`
	UsedPercent   float64   `json:"used_percent"`
	ResetsAt      time.Time `json:"resets_at"` // zero when the record did not say
	ObservedAt    time.Time `json:"observed_at"`
}

type codexWindow struct {
	UsedPercent     *float64 `json:"used_percent"`
	WindowMinutes   int64    `json:"window_minutes"`
	ResetsInSeconds *int64   `json:"resets_in_seconds"`
	ResetsAt        *int64   `json:"resets_at"` // unix seconds (newer Codex)
}

type codexRateLimits struct {
	Primary   *codexWindow `json:"primary"`
	Secondary *codexWindow `json:"secondary"`
}

// limit keeps the reading when it is newer than the one held for its window.
func (r *reader) limit(harness, window string, w *codexWindow, at time.Time) {
	if w == nil || w.UsedPercent == nil || *w.UsedPercent < 0 || *w.UsedPercent > 100 || at.IsZero() {
		return
	}
	l := Limit{Harness: harness, Window: window, WindowMinutes: max(w.WindowMinutes, 0), UsedPercent: *w.UsedPercent, ObservedAt: at.UTC()}
	switch {
	case w.ResetsAt != nil && *w.ResetsAt > 0:
		l.ResetsAt = time.Unix(*w.ResetsAt, 0).UTC()
	case w.ResetsInSeconds != nil && *w.ResetsInSeconds >= 0:
		l.ResetsAt = at.UTC().Add(time.Duration(*w.ResetsInSeconds) * time.Second)
	}
	k := harness + "\x00" + window
	if old, ok := r.limits[k]; ok && !l.ObservedAt.After(old.ObservedAt) {
		return
	}
	r.limits[k] = l
}

func (r *reader) sortedLimits() []Limit {
	out := make([]Limit, 0, len(r.limits))
	for _, l := range r.limits {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Harness != out[j].Harness {
			return out[i].Harness < out[j].Harness
		}
		return out[i].Window < out[j].Window
	})
	return out
}

// WriteLimits renders the newest subscription window readings: how full
// each window was when the harness last wrote it, and when it resets.
func WriteLimits(w io.Writer, s Scan, now time.Time) error {
	if len(s.Limits) == 0 {
		_, err := fmt.Fprintln(w, "no subscription limit readings on this machine (Codex writes them into its session records; Claude Code's show in a pane when it stops at its limit)")
		return err
	}
	fmt.Fprintln(w, "subscription limits as your machine's agent harnesses last recorded them")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HARNESS\tWINDOW\tUSED\tRESETS (UTC)\tREAD")
	for _, l := range s.Limits {
		win := l.Window
		if l.WindowMinutes > 0 {
			win = windowLabel(l.WindowMinutes)
		}
		reset := "unknown"
		if !l.ResetsAt.IsZero() {
			reset = l.ResetsAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(tw, "%s\t%s\t%.0f%%\t%s\t%s ago\n", harnessName(l.Harness), win, l.UsedPercent, reset, agoLabel(now.Sub(l.ObservedAt)))
	}
	return tw.Flush()
}

func windowLabel(min int64) string {
	switch {
	case min%(60*24*7) == 0:
		return fmt.Sprintf("%d wk", min/(60*24*7))
	case min%(60*24) == 0:
		return fmt.Sprintf("%d d", min/(60*24))
	case min%60 == 0:
		return fmt.Sprintf("%d h", min/60)
	}
	return fmt.Sprintf("%d min", min)
}

func agoLabel(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}
