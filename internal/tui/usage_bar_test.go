// SPDX-License-Identifier: Apache-2.0

package tui

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// USAGE-BAR (design 129): the border title's usage segment.

func usageMeta(pct, window string, reset, read time.Time) map[string]string {
	return map[string]string{
		domain.PaneMetaUsageWindowPct:   pct,
		domain.PaneMetaUsageWindow:      window,
		domain.PaneMetaUsageWindowReset: strconv.FormatInt(reset.UnixMilli(), 10),
		domain.PaneMetaUsageWindowRead:  strconv.FormatInt(read.UnixMilli(), 10),
	}
}

func TestNoReadingShowsNoBar(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 30, 0, 0, time.UTC)
	for name, meta := range map[string]map[string]string{
		"nil meta":            nil,
		"driver's key only":   {domain.PaneMetaUsageLimitResume: "on"},
		"unrelated meta only": {"agent.sandbox": "box"},
	} {
		if got := paneUsageLabel(meta, now, time.UTC); got != "" {
			t.Errorf("%s: label = %q; want none", name, got)
		}
	}
	var m Model
	p := domain.PaneSnapshot{ID: "p1", Title: "brave-otter", GivenName: "worker"}
	if got := m.paneBorderTitle(p); strings.ContainsAny(got, "%↻") || strings.Contains(got, "limit") {
		t.Fatalf("title with no reading = %q", got)
	}
}

func TestPaneUsageLabel(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 30, 0, 0, time.UTC)
	read := now.Add(-time.Minute)
	reading := usageMeta("62", "5h", now.Add(2*time.Hour), read)
	hit := map[string]string{
		domain.PaneMetaUsageLimit:      "codex",
		domain.PaneMetaUsageLimitReset: strconv.FormatInt(now.Add(3*time.Hour+15*time.Minute).UnixMilli(), 10),
	}
	merge := func(a, b map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range a {
			out[k] = v
		}
		for k, v := range b {
			out[k] = v
		}
		return out
	}
	with := func(k, v string) map[string]string { return merge(reading, map[string]string{k: v}) }
	est := time.FixedZone("EST", -5*3600) // fixed: the Windows host has no zoneinfo (G10)
	cases := []struct {
		name string
		meta map[string]string
		loc  *time.Location
		want string
	}{
		{"reading", reading, time.UTC, "5h 62% ↻14:30"},
		{"reading, local zone", reading, est, "5h 62% ↻09:30"},
		{"weekly reading, more than a day out: weekday", usageMeta("85", "wk", now.Add(50*time.Hour), read), time.UTC, "wk 85% ↻Sat 14:30"},
		{"reset passed", usageMeta("62", "5h", now.Add(-time.Minute), read), time.UTC, ""},
		{"pct not a number", with(domain.PaneMetaUsageWindowPct, "abc"), time.UTC, ""},
		{"pct over 100", with(domain.PaneMetaUsageWindowPct, "101"), time.UTC, ""},
		{"pct negative", with(domain.PaneMetaUsageWindowPct, "-1"), time.UTC, ""},
		{"window label not short", with(domain.PaneMetaUsageWindow, "\x1b[31mred"), time.UTC, ""},
		// LOW-1 (security-lead 15459): the label is [0-9a-z]{1,4}, never stripped
		{"window label upper case", with(domain.PaneMetaUsageWindow, "5H"), time.UTC, ""},
		{"window label five chars", with(domain.PaneMetaUsageWindow, "5hour"), time.UTC, ""},
		{"window label with a space", with(domain.PaneMetaUsageWindow, "5 h"), time.UTC, ""},
		{"window label empty", with(domain.PaneMetaUsageWindow, ""), time.UTC, ""},
		{"reset not a number", with(domain.PaneMetaUsageWindowReset, "soon"), time.UTC, ""},
		{"hit with reset", hit, time.UTC, "limit ↻15:45"},
		{"hit, reset unknown", map[string]string{domain.PaneMetaUsageLimit: "claude"}, time.UTC, "limit"},
		{"hit wins over a reading", merge(reading, hit), time.UTC, "limit ↻15:45"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := paneUsageLabel(c.meta, now, c.loc); got != c.want {
				t.Fatalf("label = %q; want %q", got, c.want)
			}
		})
	}
}

func TestPaneBorderTitleShowsUsage(t *testing.T) {
	var m Model
	now := time.Now()
	meta := usageMeta("62", "5h", now.Add(2*time.Hour), now.Add(-time.Minute))
	meta["agent.sandbox"] = "box"
	p := domain.PaneSnapshot{ID: "p1", Title: "brave-otter", GivenName: "worker", Meta: meta}
	got := m.paneBorderTitle(p)
	i, j := strings.Index(got, "[sbx:box]"), strings.Index(got, " | 5h 62% ↻")
	if j < 0 {
		t.Fatalf("title = %q; want a 5h 62%% segment", got)
	}
	if i < 0 || i > j {
		t.Fatalf("title = %q; the usage segment comes after the sandbox marker", got)
	}
}
