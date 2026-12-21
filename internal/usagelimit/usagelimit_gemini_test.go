// SPDX-License-Identifier: Apache-2.0

package usagelimit

import (
	"testing"
	"time"
)

// USAGE-BAR (design 129): Gemini CLI's limit wording, read from
// @google/gemini-cli 0.72.0 (npm tarball sha256 ab9914c5…, 2026-12-03):
// "✕ Usage limit reached for <model>." then, on the next line, "Access resets
// at <h:mm AM/PM> <short zone>." (Intl en-US, hour + 2-digit minute + short
// zone), or "You have exhausted your daily quota on this model.".

func TestDetectGeminiLimit(t *testing.T) {
	cases := []struct {
		name  string
		rows  []string
		loc   *time.Location
		reset time.Time // zero: a limit with no reset time
	}{
		{"GMT offset, passed today -> tomorrow", screen(
			"✕ Usage limit reached for gemini-2.5-pro.",
			"Access resets at 3:45 PM GMT+3.",
			"/stats model for usage details",
			"/model to switch models."),
			time.UTC, time.Date(2026, 11, 13, 12, 45, 0, 0, time.UTC)},
		{"GMT offset with minutes", screen(
			"✕ Usage limit reached for gemini-2.5-pro.",
			"Access resets at 11:00 PM GMT+5:30."),
			time.UTC, time.Date(2026, 11, 13, 17, 30, 0, 0, time.UTC)},
		{"letter zone is ambiguous: the local zone is used", screen(
			"Usage limit reached for gemini-2.5-flash.",
			"Access resets at 9:05 PM PST."),
			ny, time.Date(2026, 11, 12, 21, 5, 0, 0, ny)},
		{"UTC zone", screen(
			"✕ Usage limit reached for gemini-2.5-pro.",
			"Access resets at 7:30 AM UTC."),
			ny, time.Date(2026, 11, 13, 7, 30, 0, 0, time.UTC)},
		{"limit with no reset line", screen(
			"✕ Usage limit reached for gemini-2.5-pro.",
			"/model to switch models."),
			time.UTC, time.Time{}},
		{"daily quota, no time", screen(
			"✕ You have exhausted your daily quota on this model."),
			time.UTC, time.Time{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hit, ok := Detect("gemini", c.rows, now, c.loc)
			if !ok {
				t.Fatal("no hit")
			}
			if hit.Vendor != "gemini" {
				t.Fatalf("vendor = %q; want gemini", hit.Vendor)
			}
			if !hit.ResetAt.Equal(c.reset) || hit.ResetAt.IsZero() != c.reset.IsZero() {
				t.Fatalf("reset = %v; want %v", hit.ResetAt, c.reset)
			}
		})
	}
}

func TestDetectGeminiRefuses(t *testing.T) {
	cases := []struct {
		name, program string
		rows          []string
	}{
		{"high demand is the vendor's capacity, not the user's limit", "gemini", screen(
			"We are currently experiencing high demand for gemini-2.5-pro.",
			"We apologize and appreciate your patience.",
			"Access resets at 3:45 PM GMT+3.")},
		{"input box", "gemini", screen(
			"> Usage limit reached for gemini-2.5-pro.")},
		{"still working", "gemini", screen(
			"✕ Usage limit reached for gemini-2.5-pro.",
			"Access resets at 3:45 PM GMT+3.",
			"⠼ Thinking… (esc to cancel, 12s)")},
		{"gemini wording in a codex pane", "codex", screen(
			"✕ Usage limit reached for gemini-2.5-pro.",
			"Access resets at 3:45 PM GMT+3.")},
		{"a reset line alone", "gemini", screen(
			"Access resets at 3:45 PM GMT+3.")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if hit, ok := Detect(c.program, c.rows, now, time.UTC); ok {
				t.Fatalf("hit %+v; want none", hit)
			}
		})
	}
}
