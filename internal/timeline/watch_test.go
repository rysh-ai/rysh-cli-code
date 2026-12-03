// SPDX-License-Identifier: Apache-2.0

package timeline

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type watchRig struct {
	mu   sync.Mutex
	fp   map[string]string
	gone map[string]bool
	told []string
	now  time.Time
}

func newWatchRig() (*watchRig, *Watcher) {
	r := &watchRig{fp: map[string]string{}, gone: map[string]bool{}, now: time.Unix(1_700_000_000, 0)}
	w := NewWatcher(func(pane string) (string, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.fp[pane], !r.gone[pane]
	}, time.Minute)
	w.now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
	w.SetNotify(func(pane string) { r.mu.Lock(); r.told = append(r.told, pane); r.mu.Unlock() })
	return r, w
}

func (r *watchRig) set(pane, fp string) { r.mu.Lock(); r.fp[pane] = fp; r.mu.Unlock() }
func (r *watchRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}
func (r *watchRig) take() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := strings.Join(r.told, " ")
	r.told = nil
	return s
}

// A leased pane is told on every change, at most once per poll; the first
// poll only seeds; a touch (the daemon's own event, a remote pane's screen) is
// told at the next poll; an expired lease or a gone pane stops the watch; an
// unleased pane is never polled or told.
func TestWatcher(t *testing.T) {
	r, w := newWatchRig()
	r.set("p1", "a")
	w.Touch("p1") // not leased yet: ignored
	w.Lease("p1")
	w.Poll()
	if got := r.take(); got != "" {
		t.Fatalf("the seeding poll told %q", got)
	}
	w.Poll()
	if got := r.take(); got != "" {
		t.Fatalf("an unchanged pane was told %q", got)
	}
	r.set("p1", "b")
	w.Touch("p1")
	w.Poll()
	if got := r.take(); got != "p1" {
		t.Fatalf("a change + a touch in one poll: told %q, want one p1", got)
	}
	w.Touch("p1")
	w.Poll()
	if got := r.take(); got != "p1" {
		t.Fatalf("a touch: told %q", got)
	}
	r.advance(2 * time.Minute)
	r.set("p1", "c")
	w.Poll()
	if got := r.take(); got != "" || w.Watching("p1") {
		t.Fatalf("an expired lease was told %q / still watched", got)
	}
	w.Lease("p2")
	r.mu.Lock()
	r.gone["p2"] = true
	r.mu.Unlock()
	w.Poll()
	if w.Watching("p2") {
		t.Error("a gone pane is still watched")
	}
	var nilW *Watcher
	nilW.Lease("x")
	nilW.Touch("x")
	nilW.Poll()
}

// The recorder tells a listener which pane got an event.
func TestRecorderOnAdd(t *testing.T) {
	r := NewRecorder(5)
	var got []string
	r.SetOnAdd(func(pane string) { got = append(got, pane) })
	r.Add("p1", Event{Kind: KindAttention})
	r.Add("p2", Event{Kind: KindAttention})
	if strings.Join(got, " ") != "p1 p2" {
		t.Errorf("on add = %v", got)
	}
}

// The fingerprint of a session's files changes when claude appends to the
// transcript or to a subagent's, and is empty when there is none.
func TestSessionFingerprint(t *testing.T) {
	f := newFixture(t)
	f.prompt(1, "one")
	path := f.write()
	a := SessionFingerprint(path)
	if a == "" || a != SessionFingerprint(path) {
		t.Fatalf("fingerprint %q not stable", a)
	}
	fh, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = fh.WriteString("{}\n")
	fh.Close()
	b := SessionFingerprint(path)
	if b == a {
		t.Error("an append did not change the fingerprint")
	}
	f.subagent("s1", "c1", "Explore", "x", 2, "Read", "/x")
	c := SessionFingerprint(path)
	if c == b {
		t.Error("a new subagent did not change the fingerprint")
	}
	sub := filepath.Join(f.dir, f.session, "subagents", "agent-s1.jsonl")
	fh, _ = os.OpenFile(sub, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = fh.WriteString("{}\n")
	fh.Close()
	if SessionFingerprint(path) == c {
		t.Error("a subagent append did not change the fingerprint")
	}
	if SessionFingerprint(filepath.Join(f.dir, "none.jsonl")) != "" {
		t.Error("a missing transcript has a fingerprint")
	}
}
