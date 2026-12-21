// SPDX-License-Identifier: Apache-2.0

package actors

// usage_window.go — USAGE-BAR (design 129): how full a codex pane's
// subscription window is, from Codex's own session records, before any limit
// hit. A reading is never a hit: it never sets usage_limit, never asks for
// you and never arms a resume.
//
// The attention watcher of a codex pane asks codexWindows for the latest
// readings on its tick; the cache reads Codex's records (usagehist, CodexDir
// only, the last 6 hours) at most once a minute, on its own goroutine, so a
// pane with no codex never causes a read.

import (
	"math"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// usageWindow is one window reading as a pane shows it. The zero value is "no
// reading".
type usageWindow struct {
	Pct     int    // whole percent 0-100
	Window  string // "5h", "wk", ...
	ResetAt time.Time
	ReadAt  time.Time
}

// windowLabelOK is the label allow-list (security-lead 15459 LOW-1): a label
// that does not match is dropped, never cleaned up.
var windowLabelOK = regexp.MustCompile(`^[0-9a-z]{1,4}$`)

// usageWindowLabel names a window of minutes: "wk", "Nd", "Nh" or "Nm"; ""
// when it cannot be named in four characters.
func usageWindowLabel(minutes int64) string {
	var l string
	switch {
	case minutes <= 0:
		return ""
	case minutes == 7*24*60:
		l = "wk"
	case minutes%(24*60) == 0:
		l = strconv.FormatInt(minutes/(24*60), 10) + "d"
	case minutes%60 == 0:
		l = strconv.FormatInt(minutes/60, 10) + "h"
	default:
		l = strconv.FormatInt(minutes, 10) + "m"
	}
	if !windowLabelOK.MatchString(l) {
		return ""
	}
	return l
}

// usageWindowFor picks, for a pane running program, the fullest window
// reading whose reset has not passed and that is no older than its own window.
// Only a codex pane has readings today.
func usageWindowFor(program string, limits []usagehist.Limit, now time.Time) (usageWindow, bool) {
	if program != usagehist.HarnessCodex {
		return usageWindow{}, false
	}
	var best usageWindow
	found := false
	for _, l := range limits {
		if l.Harness != usagehist.HarnessCodex || l.ResetsAt.IsZero() || !l.ResetsAt.After(now) {
			continue
		}
		label := usageWindowLabel(l.WindowMinutes)
		if label == "" || now.Sub(l.ObservedAt) > time.Duration(l.WindowMinutes)*time.Minute {
			continue
		}
		if math.IsNaN(l.UsedPercent) {
			continue
		}
		pct := int(math.Round(math.Max(0, math.Min(100, l.UsedPercent))))
		if !found || pct > best.Pct {
			best = usageWindow{Pct: pct, Window: label, ResetAt: l.ResetsAt, ReadAt: l.ObservedAt}
			found = true
		}
	}
	return best, found
}

// paneWindowMsg carries the watcher's reading onto the pane's mailbox.
type paneWindowMsg struct{ w usageWindow }

// applyUsageWindow records the pane's reading; the zero value clears it.
func (p *PaneActor) applyUsageWindow(w usageWindow) {
	if p.window == w {
		return
	}
	p.window = w
	if p.pub != nil { // a pane with no bus (tests) has no frontend to tell
		p.notifyLayoutDirty()
	}
}

// addWindowMeta adds the live reading keys to out.
func (p *PaneActor) addWindowMeta(out map[string]string) {
	w := p.window
	if w.ResetAt.IsZero() {
		return
	}
	out[domain.PaneMetaUsageWindowPct] = strconv.Itoa(w.Pct)
	out[domain.PaneMetaUsageWindow] = w.Window
	out[domain.PaneMetaUsageWindowReset] = strconv.FormatInt(w.ResetAt.UnixMilli(), 10)
	out[domain.PaneMetaUsageWindowRead] = strconv.FormatInt(w.ReadAt.UnixMilli(), 10)
}

// codexWindowEvery is how often Codex's records are read at most.
const codexWindowEvery = time.Minute

// codexWindowCache is the one shared reading of Codex's records: at most one
// read a minute, started off the caller's goroutine, and only asked for by the
// watcher of a codex pane.
type codexWindowCache struct {
	read  func(now time.Time) []usagehist.Limit
	start func(func()) // nil = go f()

	mu      sync.Mutex
	limits  []usagehist.Limit
	readAt  time.Time // when the last read started
	reading bool
}

// get returns the last reading, starting a fresh read when the last one is a
// minute old and none is running.
func (c *codexWindowCache) get(now time.Time) []usagehist.Limit {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.reading && (c.readAt.IsZero() || now.Sub(c.readAt) >= codexWindowEvery) {
		c.reading, c.readAt = true, now
		f := func() {
			l := c.read(now)
			c.mu.Lock()
			c.limits, c.reading = l, false
			c.mu.Unlock()
		}
		if c.start != nil {
			c.start(f)
		} else {
			go f()
		}
	}
	return c.limits
}

// codexWindows is the daemon's cache.
var codexWindows = &codexWindowCache{read: readCodexLimits}

// readCodexLimits reads only Codex's session records of the last 6 hours, with
// usagehist's own file and line caps.
func readCodexLimits(now time.Time) []usagehist.Limit {
	dir := usagehist.DefaultOptions().CodexDir
	if dir == "" {
		return nil
	}
	s, err := usagehist.Read(usagehist.Options{CodexDir: dir, Hours: 6, Now: now})
	if err != nil {
		return nil
	}
	return s.Limits
}
