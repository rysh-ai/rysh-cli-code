// SPDX-License-Identifier: Apache-2.0

// Package usagelimit recognises an agent CLI that stopped at its vendor's
// usage limit, from the rows of its rendered screen, and reads when the limit
// resets (0.2.19 W3, W-G4).
//
// It is screen matching, which this codebase is right to distrust, so it is
// narrow on purpose, like actors/attention.go: only a claude, codex or gemini pane,
// only the bottom rows, only a line that BEGINS with the CLI's own limit
// wording (never the user's input box), and never while the CLI shows it is
// still working. A miss leaves the pane as it is. A hit whose reset time
// cannot be read is still a hit, with a zero ResetAt: nothing is ever resumed
// on a guessed time.
//
// Pure: no clock, no I/O. The caller passes now and the local zone.
package usagelimit

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // G10 WIN-P P3: Windows has no zoneinfo; embed it so named zones load everywhere (~450 KB)
)

// window is how many non-blank bottom rows may hold the limit line.
const window = 12

// ResumeSlack is how long after the reset a resume waits: the vendor's clock
// and ours differ, and a resume sent a second early is spent on another limit.
const ResumeSlack = 90 * time.Second

// Hit is an agent CLI stopped at its usage limit.
type Hit struct {
	Vendor  string    // "claude", "codex" or "gemini"
	ResetAt time.Time // zero when the screen did not say
}

// ResumeAt is when a resume may be sent: ResumeSlack after the reset, or zero
// when the reset time is unknown.
func (h Hit) ResumeAt() time.Time {
	if h.ResetAt.IsZero() {
		return time.Time{}
	}
	return h.ResetAt.Add(ResumeSlack)
}

var (
	claudeEpoch = regexp.MustCompile(`^Claude AI usage limit reached\|(\d{9,11})\b`)
	claudeLine  = regexp.MustCompile(`(?i)^(?:claude (?:ai )?usage limit reached|(?:[a-z0-9-]+ ){0,2}limit reached|you['’]ve hit your limit)\b(.*)$`)
	codexLine   = regexp.MustCompile(`(?i)^you['’]ve hit your usage limit\b(.*)$`)
	// Gemini CLI (0.72.0, design 129): "Usage limit reached for <model>." with
	// "Access resets at 3:45 PM GMT+3." on the next line, or the daily quota.
	geminiLine  = regexp.MustCompile(`(?i)^(?:usage limit reached for \S+|you have exhausted your daily quota on this model\b)`)
	geminiReset = regexp.MustCompile(`(?i)^access resets at (\d{1,2}:\d{2}\s*[ap]m)\s+(\S+?)\.?$`)
	gmtOffset   = regexp.MustCompile(`^(?:GMT|UTC)(?:([+-])(\d{1,2})(?::(\d{2}))?)?$`)

	resetPhrase = regexp.MustCompile(`(?i)\bresets?(?:\s+at)?\s+(.+?)\s*(?:\(([A-Za-z_]+(?:/[A-Za-z0-9_+-]+)+)\))?\s*\.?\s*$`)
	tryIn       = regexp.MustCompile(`(?i)\btry again in\s+(.+?)\s*\.?\s*$`)
	tryAt       = regexp.MustCompile(`(?i)\btry again at\s+(.+?)\s*\.?\s*$`)

	clock     = `(\d{1,2})(?::(\d{2}))?\s*([ap]\.?m\.?)`
	onlyClock = regexp.MustCompile(`(?i)^` + clock + `$`)
	dayClock  = regexp.MustCompile(`(?i)^(mon|tue|wed|thu|fri|sat|sun)[a-z]*,?\s+(?:at\s+)?` + clock + `$`)
	dateClock = regexp.MustCompile(`(?i)^(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(?:(\d{4}),?\s+)?(?:at\s+)?` + clock + `$`)
	durPart   = regexp.MustCompile(`(?i)(\d+)\s*(days?|d|hours?|hrs?|h|minutes?|mins?|m|seconds?|secs?|s)\b`)
)

var weekdays = map[string]time.Weekday{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
var months = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}

// Detect reports whether the screen of a pane running program shows that
// program stopped at its usage limit. loc is the zone for a reset time the
// line gives without one.
func Detect(program string, rows []string, now time.Time, loc *time.Location) (Hit, bool) {
	if program != "claude" && program != "codex" && program != "gemini" {
		return Hit{}, false
	}
	if loc == nil {
		loc = time.Local
	}
	var lines []string
	for _, r := range rows {
		if c := clean(r); c != "" {
			lines = append(lines, c)
		}
	}
	if len(lines) > window {
		lines = lines[len(lines)-window:]
	}
	for _, l := range lines {
		low := strings.ToLower(l)
		if strings.Contains(low, "esc to i") || strings.Contains(low, "esc to cancel") { // still working
			return Hit{}, false
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if strings.HasPrefix(l, ">") || strings.HasPrefix(l, "›") {
			continue // an input box: the user's words, not the CLI's
		}
		if program == "claude" {
			if m := claudeEpoch.FindStringSubmatch(l); m != nil {
				n, _ := strconv.ParseInt(m[1], 10, 64)
				return Hit{Vendor: "claude", ResetAt: time.Unix(n, 0)}, true
			}
			if m := claudeLine.FindStringSubmatch(l); m != nil {
				return Hit{Vendor: "claude", ResetAt: claudeReset(m[1], now, loc)}, true
			}
			continue
		}
		if program == "gemini" {
			if geminiLine.MatchString(l) {
				next := ""
				if i+1 < len(lines) {
					next = lines[i+1]
				}
				return Hit{Vendor: "gemini", ResetAt: geminiResetAt(next, now, loc)}, true
			}
			continue
		}
		if m := codexLine.FindStringSubmatch(l); m != nil {
			return Hit{Vendor: "codex", ResetAt: codexReset(m[1], now, loc)}, true
		}
	}
	return Hit{}, false
}

// clean drops the box drawing and transcript glyphs a VTerm row carries.
func clean(r string) string {
	return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(r), "│|╭╮╰╯─⎿■●•*⏺✕ \t"))
}

func claudeReset(rest string, now time.Time, loc *time.Location) time.Time {
	m := resetPhrase.FindStringSubmatch(rest)
	if m == nil {
		return time.Time{}
	}
	if m[2] != "" {
		if z, err := time.LoadLocation(m[2]); err == nil {
			loc = z
		}
	}
	return parseWhen(m[1], now, loc)
}

// geminiResetAt reads Gemini's "Access resets at 3:45 PM GMT+3." line. A
// GMT/UTC offset is exact; a letter zone ("PST") is ambiguous, so the clock is
// read in loc, the zone the pane runs in.
func geminiResetAt(line string, now time.Time, loc *time.Location) time.Time {
	m := geminiReset.FindStringSubmatch(line)
	if m == nil {
		return time.Time{}
	}
	if z := gmtOffset.FindStringSubmatch(strings.ToUpper(m[2])); z != nil {
		h, _ := strconv.Atoi(z[2])
		mm, _ := strconv.Atoi(z[3])
		off := (h*60 + mm) * 60
		if z[1] == "-" {
			off = -off
		}
		if h > 14 || mm > 59 {
			return time.Time{}
		}
		loc = time.FixedZone(m[2], off)
	}
	return parseWhen(m[1], now, loc)
}

func codexReset(rest string, now time.Time, loc *time.Location) time.Time {
	if m := tryIn.FindStringSubmatch(rest); m != nil {
		var d time.Duration
		for _, p := range durPart.FindAllStringSubmatch(m[1], -1) {
			n, _ := strconv.Atoi(p[1])
			switch u := strings.ToLower(p[2]); {
			case strings.HasPrefix(u, "d"):
				d += time.Duration(n) * 24 * time.Hour
			case strings.HasPrefix(u, "h"):
				d += time.Duration(n) * time.Hour
			case strings.HasPrefix(u, "m"):
				d += time.Duration(n) * time.Minute
			default:
				d += time.Duration(n) * time.Second
			}
		}
		if d > 0 {
			return now.Add(d)
		}
		return time.Time{}
	}
	if m := tryAt.FindStringSubmatch(rest); m != nil {
		return parseWhen(m[1], now, loc)
	}
	return time.Time{}
}

// parseWhen reads "3pm", "5:30pm", "Mon 9am", "Nov 14, 1pm" or
// "Nov 14th, 2026 3:01 AM" as the next such moment at or after now in loc
// (a date with a year is taken as given). Anything else is zero.
func parseWhen(s string, now time.Time, loc *time.Location) time.Time {
	s = strings.TrimSpace(s)
	n := now.In(loc)
	if m := onlyClock.FindStringSubmatch(s); m != nil {
		h, min := hourMin(m[1], m[2], m[3])
		t := time.Date(n.Year(), n.Month(), n.Day(), h, min, 0, 0, loc)
		if !t.After(now) {
			t = t.AddDate(0, 0, 1)
		}
		return t
	}
	if m := dayClock.FindStringSubmatch(s); m != nil {
		h, min := hourMin(m[2], m[3], m[4])
		want := weekdays[strings.ToLower(m[1][:3])]
		t := time.Date(n.Year(), n.Month(), n.Day(), h, min, 0, 0, loc)
		t = t.AddDate(0, 0, (int(want)-int(n.Weekday())+7)%7)
		if !t.After(now) {
			t = t.AddDate(0, 0, 7)
		}
		return t
	}
	if m := dateClock.FindStringSubmatch(s); m != nil {
		day, _ := strconv.Atoi(m[2])
		h, min := hourMin(m[4], m[5], m[6])
		year := n.Year()
		if m[3] != "" {
			year, _ = strconv.Atoi(m[3])
		}
		t := time.Date(year, months[strings.ToLower(m[1][:3])], day, h, min, 0, 0, loc)
		if m[3] == "" && !t.After(now) {
			t = t.AddDate(1, 0, 0)
		}
		return t
	}
	return time.Time{}
}

func hourMin(h, min, ampm string) (int, int) {
	hh, _ := strconv.Atoi(h)
	mm, _ := strconv.Atoi(min)
	pm := strings.HasPrefix(strings.ToLower(ampm), "p")
	switch {
	case hh == 12 && !pm:
		hh = 0
	case hh < 12 && pm:
		hh += 12
	}
	return hh, mm
}
