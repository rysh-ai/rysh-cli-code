// SPDX-License-Identifier: Apache-2.0

package usagelimit

import (
	"testing"
	"time"
)

// Fixtures are the CLIs' limit wordings as they print them (Claude Code and
// Codex CLI, public releases through 2026-11). No live screen was recorded for
// this row: the lines are copied into screens of the shape the pane's VTerm
// renders (box glyphs, the transcript marker, blank rows).

var (
	ny, _     = time.LoadLocation("America/New_York")
	london, _ = time.LoadLocation("Europe/London")
	// Thursday 2026-11-12 18:00 UTC.
	now = time.Date(2026, 11, 12, 18, 0, 0, 0, time.UTC)
)

func screen(lines ...string) []string {
	rows := []string{"╭─────────────────────────────╮", ""}
	rows = append(rows, lines...)
	return append(rows, "", "╰─────────────────────────────╯")
}

func TestDetect(t *testing.T) {
	cases := []struct {
		name, program, line string
		vendor              string
		reset               time.Time // zero: a limit with no reset time
	}{
		{"claude old wording + tz", "claude",
			"  ⎿  Claude usage limit reached. Your limit will reset at 3pm (America/New_York).",
			"claude", time.Date(2026, 11, 12, 15, 0, 0, 0, ny)},
		{"claude 5-hour, past today -> tomorrow", "claude",
			"  ⎿  5-hour limit reached ∙ resets 3pm",
			"claude", time.Date(2026, 11, 13, 15, 0, 0, 0, time.UTC)},
		{"claude weekly with weekday", "claude",
			"  ⎿  Weekly limit reached ∙ resets Mon 9am",
			"claude", time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)},
		{"claude model weekly with date", "claude",
			"  ⎿  Opus weekly limit reached ∙ resets Nov 14, 1pm",
			"claude", time.Date(2026, 11, 14, 13, 0, 0, 0, time.UTC)},
		{"claude hit your limit, minutes + tz", "claude",
			"  ⎿  You've hit your limit · resets 5:30pm (Europe/London)",
			"claude", time.Date(2026, 11, 12, 17, 30, 0, 0, london).Add(24 * time.Hour)},
		{"claude epoch form", "claude",
			"Claude AI usage limit reached|1763060400",
			"claude", time.Unix(1763060400, 0)},
		{"claude no reset time", "claude",
			"  ⎿  Claude usage limit reached.",
			"claude", time.Time{}},
		{"codex duration words", "codex",
			"■ You've hit your usage limit. Upgrade to Pro (https://openai.com/chatgpt/pricing) or try again in 2 days 3 hours 4 minutes.",
			"codex", now.Add(51*time.Hour + 4*time.Minute)},
		{"codex short duration", "codex",
			"■ You've hit your usage limit. Try again in 4h 12m.",
			"codex", now.Add(4*time.Hour + 12*time.Minute)},
		{"codex absolute date", "codex",
			"■ You've hit your usage limit. Upgrade to Plus to continue using Codex (https://openai.com/chatgpt/pricing), or try again at Nov 14th, 2026 3:01 AM.",
			"codex", time.Date(2026, 11, 14, 3, 1, 0, 0, time.UTC)},
		{"codex time today", "codex",
			"■ You've hit your usage limit. Try again at 8:56 PM.",
			"codex", time.Date(2026, 11, 12, 20, 56, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, ok := Detect(c.program, screen(c.line), now, time.UTC)
			if !ok {
				t.Fatalf("no hit for %q", c.line)
			}
			if h.Vendor != c.vendor {
				t.Errorf("vendor = %q, want %q", h.Vendor, c.vendor)
			}
			if !h.ResetAt.Equal(c.reset) {
				t.Errorf("reset = %v, want %v", h.ResetAt, c.reset)
			}
		})
	}
}

func TestDetectRefuses(t *testing.T) {
	cases := []struct {
		name, program string
		rows          []string
	}{
		{"still working", "claude", screen("  ⎿  5-hour limit reached ∙ resets 3pm", "✻ Thinking… (esc to interrupt)")},
		{"the user's own input box", "claude", screen("│ > why does it say 5-hour limit reached ∙ resets 3pm?")},
		{"codex input box", "codex", screen("› You've hit your usage limit. Try again in 4h 12m.")},
		{"not an agent program", "bash", screen("5-hour limit reached ∙ resets 3pm")},
		{"a warning, not a limit", "claude", screen("  ⎿  Approaching usage limit · resets at 10pm")},
		{"scrolled far up", "claude", append(screen("  ⎿  5-hour limit reached ∙ resets 3pm"), manyRows(20)...)},
		{"claude wording in a codex pane", "codex", screen("  ⎿  5-hour limit reached ∙ resets 3pm")},
		{"empty", "claude", nil},
	}
	for _, c := range cases {
		if h, ok := Detect(c.program, c.rows, now, time.UTC); ok {
			t.Errorf("%s: unexpected hit %+v", c.name, h)
		}
	}
}

func manyRows(n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, "  ⎿  some later output line")
	}
	return out
}

func TestResumeAt(t *testing.T) {
	h := Hit{Vendor: "claude", ResetAt: now.Add(time.Hour)}
	if got := h.ResumeAt(); !got.Equal(now.Add(time.Hour + ResumeSlack)) {
		t.Errorf("ResumeAt = %v", got)
	}
	if !(Hit{Vendor: "claude"}).ResumeAt().IsZero() {
		t.Error("no reset time: no resume time")
	}
}
