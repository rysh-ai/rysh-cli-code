// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"testing"
	"time"
)

// SC-C4 part C (C2): the sharer's focus goes to .focus only for a pane inside
// the share's scope, only when it changes, at most 5 per second, the last one
// winning.
func TestShareFocusSendsChangesInScopeAtMostFivePerSecond(t *testing.T) {
	now := time.Date(2026, 11, 20, 5, 0, 0, 0, time.UTC)
	f := shareFocus{now: func() time.Time { return now }}
	scope := map[string]bool{"p1": true, "p2": true, "p3": true}
	step := func(d time.Duration, active string) string {
		now = now.Add(d)
		id, ok := f.next(active, scope)
		if !ok {
			return ""
		}
		return id
	}
	if got := step(0, "p1"); got != "p1" {
		t.Fatalf("first focus: %q", got)
	}
	if got := step(500*time.Millisecond, "p1"); got != "" {
		t.Errorf("unchanged focus re-sent: %q", got)
	}
	if got := step(0, "outside"); got != "" {
		t.Errorf("a pane outside the scope was sent: %q", got)
	}
	if got := step(0, ""); got != "" {
		t.Errorf("no focus was sent: %q", got)
	}
	if got := step(300*time.Millisecond, "p2"); got != "p2" {
		t.Fatalf("change after the window: %q", got)
	}
	// Inside the 200 ms window: held, and only the last one goes out.
	if got := step(50*time.Millisecond, "p3"); got != "" {
		t.Errorf("sent inside the window: %q", got)
	}
	if got := step(50*time.Millisecond, "p1"); got != "" {
		t.Errorf("sent inside the window: %q", got)
	}
	if got := step(150*time.Millisecond, "p1"); got != "p1" {
		t.Fatalf("after the window the last focus goes out: %q", got)
	}
}

// The share actor publishes through the seam, once per change.
func TestUpstreamShareMaybePublishFocus(t *testing.T) {
	var sent []string
	u := &UpstreamShareActor{shareID: "s1", entityType: "tab", focusPub: func(id string) { sent = append(sent, id) }}
	u.focus.now = func() time.Time { return time.Unix(0, 0) }
	seen := map[string]bool{"p1": true}
	u.maybePublishFocus("p1", seen)
	u.maybePublishFocus("p1", seen)
	u.maybePublishFocus("p9", seen)
	if len(sent) != 1 || sent[0] != "p1" {
		t.Fatalf("sent = %v, want [p1]", sent)
	}
	// A lane/group share counts only its own panes, even if the doc shows more.
	sent = nil
	l := &UpstreamShareActor{shareID: "s2", entityType: "lane", paneIDs: []string{"a"}, focusPub: func(id string) { sent = append(sent, id) }}
	l.focus.now = func() time.Time { return time.Unix(0, 0) }
	l.maybePublishFocus("b", map[string]bool{"a": true, "b": true})
	if len(sent) != 0 {
		t.Fatalf("a pane outside the lane share's panes was sent: %v", sent)
	}
}
