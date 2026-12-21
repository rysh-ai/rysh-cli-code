// SPDX-License-Identifier: Apache-2.0

package actors

// usage_limit.go — claude or codex stopped at its vendor's usage limit
// (0.2.19 W3, W-G4).
//
// The attention watcher reads a quiet screen; the same read is scanned by
// internal/usagelimit. A limit shows in the pane's live meta (usage_limit,
// usage_limit.reset_at, usage_limit.since) and in `##limit`. It asks for you
// (attention reason usage-limit) unless the pane's driver opted in to resume
// (`##limit resume on <pane>`, durable meta usage_limit.resume=on): then, once
// the reset time plus usagelimit.ResumeSlack has passed, rysh types the resume
// text ("continue" unless usage_limit.resume_text says otherwise) into the
// pane ONCE — only if the same limit is still showing, the same CLI is still
// in the foreground, and nobody typed into the pane since it was seen. A limit
// without a readable reset time is never resumed.
//
// This is the one place rysh types into an agent pane on its own, which is why
// it is opt-in per pane, fixed-text, once per limit, and logged.

import (
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/usagelimit"
)

// limitState is one pane's usage-limit state.
type limitState struct {
	active bool
	hit    usagelimit.Hit
	since  time.Time
}

// limitSameReset is how far two readings of one limit's reset time may differ
// and still be the same limit: a relative "try again in 4h 12m" read twice a
// minute apart gives two reset times a minute apart.
const limitSameReset = 2 * time.Minute

// limitTracker decides the usage-limit state of one pane from screen reads.
// Pure: the watcher feeds it, and it is tested without a PTY.
type limitTracker struct{ st limitState }

// observe takes one screen read of a pane running program.
func (lt *limitTracker) observe(program string, rows []string, now time.Time, loc *time.Location) (bool, limitState) {
	hit, ok := usagelimit.Detect(program, rows, now, loc)
	if !ok {
		if lt.st.active {
			lt.st = limitState{}
			return true, lt.st
		}
		return false, lt.st
	}
	if lt.st.active && lt.st.hit.Vendor == hit.Vendor {
		d := lt.st.hit.ResetAt.Sub(hit.ResetAt)
		if d < 0 {
			d = -d
		}
		if d <= limitSameReset && lt.st.hit.ResetAt.IsZero() == hit.ResetAt.IsZero() {
			return false, lt.st
		}
	}
	lt.st = limitState{active: true, hit: hit, since: now}
	return true, lt.st
}

// input clears the state when the user typed into the pane after it was seen.
func (lt *limitTracker) input(lastInput time.Time) (bool, limitState) {
	if lt.st.active && lastInput.After(lt.st.since) {
		lt.st = limitState{}
		return true, lt.st
	}
	return false, lt.st
}

// paneLimitMsg carries the watcher's verdict onto the pane's mailbox.
type paneLimitMsg struct{ st limitState }

// paneLimitResumeMsg is the resume timer firing for the limit seen at since.
type paneLimitResumeMsg struct{ since time.Time }

// limitResumeDue decides whether a resume may be typed now.
func limitResumeDue(st limitState, now, lastInput time.Time, program string, resumeOn bool) bool {
	if !st.active || !resumeOn {
		return false
	}
	at := st.hit.ResumeAt()
	if at.IsZero() || now.Before(at) {
		return false
	}
	if program == "" || program != st.hit.Vendor {
		return false
	}
	return !lastInput.After(st.since)
}

func (p *PaneActor) limitResumeOn() bool {
	return p.meta[domain.PaneMetaUsageLimitResume] == "on"
}

// resumeTextMax caps the resume text (W3-1).
const resumeTextMax = 200

// validResumeText reports whether text may be typed + Enter into an agent
// (W3-1, security-lead ledger 321): one line of printable characters, at most
// resumeTextMax, and not starting (after spaces) with '!' — a shell command in
// Claude Code — or '/' — a slash command.
func validResumeText(text string) bool {
	t := strings.TrimLeft(text, " ")
	if t == "" || len([]rune(text)) > resumeTextMax || strings.HasPrefix(t, "!") || strings.HasPrefix(t, "/") {
		return false
	}
	for _, r := range text {
		if r != ' ' && !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// resumeText is what a resume types: the driver's text, or "continue".
func (p *PaneActor) resumeText() string {
	if t := p.meta[domain.PaneMetaUsageLimitResumeText]; t != "" {
		return t
	}
	return "continue"
}

// syncLimitQuiet re-derives whether rysh will resume the current limit itself,
// from the durable meta, however that meta was last written.
func (p *PaneActor) syncLimitQuiet() {
	p.attn.limitQuiet = p.limitResumeOn() && !p.limit.hit.ResumeAt().IsZero() && validResumeText(p.resumeText())
}

// applyLimit records the watcher's verdict.
func (p *PaneActor) applyLimit(st limitState) {
	before, _ := p.attn.effective()
	p.limit = st
	p.attn.limitSince = 0
	if st.active {
		p.attn.limitSince = st.since.UnixMilli()
		slog.Info("usage limit seen", "pane", p.id, "vendor", st.hit.Vendor, "reset_at", st.hit.ResetAt)
	}
	p.syncLimitQuiet()
	p.scheduleLimitResume()
	p.scheduleLimitRotate()
	p.attentionChanged(before)
}

// refreshLimitResume follows a change of the driver's resume choice.
func (p *PaneActor) refreshLimitResume() {
	before, _ := p.attn.effective()
	p.syncLimitQuiet()
	p.scheduleLimitResume()
	p.scheduleLimitRotate()
	p.attentionChanged(before)
}

// scheduleLimitResume arms (or disarms) the one resume for the current limit.
func (p *PaneActor) scheduleLimitResume() {
	if p.limitTimer != nil {
		p.limitTimer.Stop()
		p.limitTimer = nil
	}
	at := p.limit.hit.ResumeAt()
	if !p.limit.active || !p.limitResumeOn() || at.IsZero() || p.limitResumeSend == nil {
		return
	}
	since, send := p.limit.since, p.limitResumeSend
	p.limitTimer = time.AfterFunc(time.Until(at), func() { send(since) })
}

// resumeAfterLimit types the resume text once, if it is still due.
func (p *PaneActor) resumeAfterLimit(since time.Time) {
	if !p.limit.active || !p.limit.since.Equal(since) {
		return // a different (or no) limit now: that one has its own timer
	}
	var lastInput time.Time
	if n := p.lastInputNano.Load(); n != 0 {
		lastInput = time.Unix(0, n)
	}
	if !limitResumeDue(p.limit, time.Now(), lastInput, p.Program(), p.limitResumeOn()) {
		return
	}
	text := p.resumeText()
	if !validResumeText(text) {
		// W3-1: never type a text that could run a shell or slash command.
		slog.Warn("usage limit: not resuming: the stored resume text is not one plain line", "pane", p.id)
		return
	}
	slog.Info("usage limit: resuming", "pane", p.id, "vendor", p.limit.hit.Vendor, "reset_at", p.limit.hit.ResetAt)
	p.submitToPTY(text)
	p.applyLimit(limitState{})
}

// addLimitMeta adds the live usage-limit keys to out.
func (p *PaneActor) addLimitMeta(out map[string]string) {
	if !p.limit.active {
		return
	}
	out[domain.PaneMetaUsageLimit] = p.limit.hit.Vendor
	out[domain.PaneMetaUsageLimitSince] = strconv.FormatInt(p.limit.since.UnixMilli(), 10)
	if !p.limit.hit.ResetAt.IsZero() {
		out[domain.PaneMetaUsageLimitReset] = strconv.FormatInt(p.limit.hit.ResetAt.UnixMilli(), 10)
	}
}
