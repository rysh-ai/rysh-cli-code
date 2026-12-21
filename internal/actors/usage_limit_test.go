// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/usagelimit"
)

// 0.2.19 W3 (W-G4): a claude/codex pane that stopped at its usage limit is
// seen by the attention watcher, carries the reset time in its live meta, and
// — only when its driver opted in — is resumed once after the reset.

var limitRows = []string{
	"╭──────────────────────────────╮",
	"  ⎿  5-hour limit reached ∙ resets 3pm",
	"",
	"│ >                            │",
	"╰──────────────────────────────╯",
}

func TestLimitTracker(t *testing.T) {
	now := time.Date(2026, 11, 12, 18, 0, 0, 0, time.UTC)
	var lt limitTracker
	changed, st := lt.observe("claude", limitRows, now, time.UTC)
	if !changed || !st.active || st.hit.Vendor != "claude" || st.hit.ResetAt.IsZero() || !st.since.Equal(now) {
		t.Fatalf("raise: changed=%v %+v", changed, st)
	}
	if changed, _ := lt.observe("claude", limitRows, now.Add(time.Second), time.UTC); changed {
		t.Error("the same limit seen again is not a change")
	}
	// The user typed after it was raised: they are on it.
	if changed, st := lt.input(now.Add(2 * time.Second)); !changed || st.active {
		t.Errorf("input after the raise must clear: changed=%v %+v", changed, st)
	}
	// Input from before the raise does not.
	lt = limitTracker{}
	lt.observe("claude", limitRows, now, time.UTC)
	if changed, _ := lt.input(now.Add(-time.Second)); changed {
		t.Error("input from before the raise cleared it")
	}
	if changed, st := lt.observe("claude", []string{"  ⎿  done"}, now.Add(time.Minute), time.UTC); !changed || st.active {
		t.Errorf("the limit line gone must clear: %v %+v", changed, st)
	}
	lt.observe("claude", limitRows, now, time.UTC)
	if changed, st := lt.observe("", limitRows, now, time.UTC); !changed || st.active {
		t.Errorf("back at the shell must clear: %v %+v", changed, st)
	}
}

func TestWatchAttentionReportsUsageLimit(t *testing.T) {
	p := &PaneActor{id: "limit-pane"}
	p.programAtomic.Store("claude")
	p.attentionSend.Store(func(bool) {})
	got := make(chan limitState, 4)
	p.limitSend.Store(func(st limitState) { got <- st })
	p.lastOutputNano.Store(time.Now().Add(-time.Second).UnixNano())
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		p.watchAttention(&fakeScreen{rows: limitRows}, stop)
		close(done)
	}()
	select {
	case st := <-got:
		if !st.active || st.hit.Vendor != "claude" {
			t.Fatalf("first limit verdict = %+v", st)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no usage-limit verdict from a quiet limit screen")
	}
	close(stop)
	<-done
}

func TestPaneLimitMetaAndAttention(t *testing.T) {
	reset := time.Date(2026, 11, 12, 20, 0, 0, 0, time.UTC)
	p := &PaneActor{id: "limit-pane"}
	p.applyLimit(limitState{active: true, hit: usagelimit.Hit{Vendor: "claude", ResetAt: reset}, since: reset.Add(-time.Hour)})
	m := p.withAttentionMeta(nil)
	if m[domain.PaneMetaUsageLimit] != "claude" || m[domain.PaneMetaUsageLimitReset] != strconv.FormatInt(reset.UnixMilli(), 10) {
		t.Errorf("live meta = %v", m)
	}
	if reason, ok := domain.PaneNeedsYou(m); !ok || reason != domain.AttentionReasonUsageLimit {
		t.Errorf("a limited pane with no resume needs you: %q %v", reason, ok)
	}
	// With resume on, rysh will continue it: it does not need you.
	p.setMeta(domain.PaneMetaUsageLimitResume, "on")
	m = p.withAttentionMeta(p.metaCopy())
	if _, ok := domain.PaneNeedsYou(m); ok {
		t.Error("a pane rysh will resume must not ask for you")
	}
	if m[domain.PaneMetaUsageLimit] != "claude" {
		t.Error("the limit keys stay visible with resume on")
	}
	// A restart restores meta: the live keys go, the driver's choice stays.
	restored := withoutAttentionMeta(m)
	if restored[domain.PaneMetaUsageLimit] != "" || restored[domain.PaneMetaUsageLimitReset] != "" || restored[domain.PaneMetaUsageLimitResume] != "on" {
		t.Errorf("restored meta = %v", restored)
	}
	p.applyLimit(limitState{})
	if m := p.withAttentionMeta(nil); m[domain.PaneMetaUsageLimit] != "" {
		t.Errorf("cleared limit still in meta: %v", m)
	}
}

func TestLimitResumeDue(t *testing.T) {
	since := time.Date(2026, 11, 12, 18, 0, 0, 0, time.UTC)
	st := limitState{active: true, since: since, hit: usagelimit.Hit{Vendor: "codex", ResetAt: since.Add(time.Hour)}}
	at := st.hit.ResumeAt()
	cases := []struct {
		name     string
		st       limitState
		now, in  time.Time
		program  string
		resumeOn bool
		want     bool
	}{
		{"due", st, at, time.Time{}, "codex", true, true},
		{"resume off", st, at, time.Time{}, "codex", false, false},
		{"too early", st, at.Add(-time.Second), time.Time{}, "codex", true, false},
		{"user typed since", st, at, since.Add(time.Minute), "codex", true, false},
		{"program gone", st, at, time.Time{}, "", true, false},
		{"other program", st, at, time.Time{}, "vim", true, false},
		{"no reset time", limitState{active: true, since: since, hit: usagelimit.Hit{Vendor: "codex"}}, at, time.Time{}, "codex", true, false},
		{"not limited", limitState{}, at, time.Time{}, "codex", true, false},
	}
	for _, c := range cases {
		if got := limitResumeDue(c.st, c.now, c.in, c.program, c.resumeOn); got != c.want {
			t.Errorf("%s: due = %v, want %v", c.name, got, c.want)
		}
	}
}

// needReadDeadline skips the test where a pipe takes no read deadline
// (Windows): its "nothing was typed" reads would block for ever. G10 run
// f030df4c hung the package here for 9 minutes. The skip is not a pass.
func needReadDeadline(t *testing.T, r *os.File) {
	t.Helper()
	if err := r.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Skipf("SKIP (NOT a pass): read deadlines unsupported: %v", err)
	}
}

// The resume path end to end inside the pane: the timer fires, the mailbox
// message types the text ONCE, and a pane the user typed into is left alone.
func TestResumeAfterLimitTypesOnce(t *testing.T) {
	newPane := func(t *testing.T) (*PaneActor, *os.File, chan time.Time) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close(); w.Close() })
		needReadDeadline(t, r)
		p := &PaneActor{id: "resume-pane", ptyFile: w}
		p.programAtomic.Store("codex")
		p.setMeta(domain.PaneMetaUsageLimitResume, "on")
		fired := make(chan time.Time, 2)
		p.limitResumeSend = func(s time.Time) { fired <- s }
		return p, r, fired
	}
	since := time.Now().Add(-2 * time.Hour)
	st := limitState{active: true, since: since, hit: usagelimit.Hit{Vendor: "codex", ResetAt: since}}

	p, r, fired := newPane(t)
	p.applyLimit(st) // reset long past: the timer fires at once
	var got time.Time
	select {
	case got = <-fired:
	case <-time.After(3 * time.Second):
		t.Fatal("the resume timer did not fire")
	}
	p.resumeAfterLimit(got)
	p.resumeAfterLimit(got) // a second firing types nothing
	buf := make([]byte, 64)
	_ = r.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _ := r.Read(buf)
	if string(buf[:n]) != "continue\r" {
		t.Errorf("typed %q, want %q", buf[:n], "continue\r")
	}
	if p.limit.active {
		t.Error("the limit is still recorded after the resume")
	}
	_ = r.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, _ := r.Read(buf); n != 0 {
		t.Errorf("a second resume typed %q", buf[:n])
	}

	// The user typed after the limit was seen: nothing is typed.
	p, r, fired = newPane(t)
	p.lastInputNano.Store(since.Add(time.Minute).UnixNano())
	p.applyLimit(st)
	p.resumeAfterLimit(<-fired)
	_ = r.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, _ := r.Read(buf); n != 0 {
		t.Errorf("typed %q into a pane the user had typed into", buf[:n])
	}
}

// W3-1 (security-lead ledger 321): the resume text is typed + Enter into an
// agent. In Claude Code a leading '!' runs a shell command and '/' a slash
// command, so only one printable line, <= 200 chars, not starting with either.
func TestValidResumeText(t *testing.T) {
	for _, ok := range []string{"continue", "go on, the limit reset", strings.Repeat("a", 200), "keep going! (from 50%)"} {
		if !validResumeText(ok) {
			t.Errorf("%q must be accepted", ok)
		}
	}
	for _, bad := range []string{"", "  ", "!rm -rf ~", "  !id", "/clear", " /model opus", "line1\nline2", "a\rb", "tab\there", "\x1b[2J", "bell\a", strings.Repeat("a", 201), "c\u0085x"} {
		if validResumeText(bad) {
			t.Errorf("%q must be refused", bad)
		}
	}
}

// A stored text that is not valid (a restored file can set it) is never typed:
// no resume, and the pane asks for you instead.
func TestResumeRefusesAnInvalidStoredText(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	needReadDeadline(t, r)
	p := &PaneActor{id: "resume-pane", ptyFile: w}
	p.programAtomic.Store("claude")
	p.setMeta(domain.PaneMetaUsageLimitResume, "on")
	p.setMeta(domain.PaneMetaUsageLimitResumeText, "!touch /tmp/w31-pwned")
	fired := make(chan time.Time, 1)
	p.limitResumeSend = func(s time.Time) { fired <- s }
	since := time.Now().Add(-2 * time.Hour)
	p.applyLimit(limitState{active: true, since: since, hit: usagelimit.Hit{Vendor: "claude", ResetAt: since}})
	if reason, ok := domain.PaneNeedsYou(p.withAttentionMeta(p.metaCopy())); !ok || reason != domain.AttentionReasonUsageLimit {
		t.Errorf("a pane rysh will not resume must ask for you: %q %v", reason, ok)
	}
	select {
	case got := <-fired:
		p.resumeAfterLimit(got)
	case <-time.After(300 * time.Millisecond):
	}
	buf := make([]byte, 64)
	_ = r.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, _ := r.Read(buf); n != 0 {
		t.Errorf("typed %q", buf[:n])
	}
}

// Restore never brings back the resume choice or its text, nor a bad session
// id at start-up heal: both are set by the pane's driver, never by a file.
func TestRestoreDropsResumeMeta(t *testing.T) {
	m := &sessionManifest{Tabs: []manifestTab{{Lanes: []manifestLane{{Stacks: []manifestStack{{Panes: []manifestPane{
		{ID: "pa", Meta: map[string]string{domain.PaneMetaUsageLimitResume: "on", domain.PaneMetaUsageLimitResumeText: "continue", "task": "keep"}},
	}}}}}}}}
	plan := planRestore(m, map[string]restoreLivePane{"pa": {}}, func(string, string) bool { return false }, func(string) bool { return false }, false)
	if _, ok := plan.meta["pa"][domain.PaneMetaUsageLimitResume]; ok {
		t.Error("usage_limit.resume was restored")
	}
	if _, ok := plan.meta["pa"][domain.PaneMetaUsageLimitResumeText]; ok {
		t.Error("usage_limit.resume_text was restored")
	}
	if plan.meta["pa"]["task"] != "keep" {
		t.Errorf("other meta must restore: %v", plan.meta)
	}

	idx := map[string]manifestPane{"ph": {ID: "ph", Meta: map[string]string{
		domain.PaneMetaUsageLimitResume: "on", metaClaudeSessionID: "x; touch /tmp/w31", "task": "keep"}}}
	startupManifest.Store(&idx)
	t.Cleanup(func() { startupManifest.Store(nil) })
	p := &PaneActor{id: "ph"}
	p.healFromManifest()
	if p.meta[domain.PaneMetaUsageLimitResume] != "" || p.meta[metaClaudeSessionID] != "" || p.meta["task"] != "keep" {
		t.Errorf("healed meta = %v", p.meta)
	}
}
