// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// G3a part 2: diff_changed. The panel is told "this pane's diff changed",
// never the diff, once the change settles; only panes a panel has read are
// watched, and only for a lease.

func TestFingerprintFollowsTheWorktree(t *testing.T) {
	dir, _ := agentRepo(t)
	ctx := context.Background()
	fp := func() string {
		t.Helper()
		s, err := Fingerprint(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	tick := time.Now().Add(-time.Hour)
	bump := func(name string) { // distinct mtime even within one clock tick
		tick = tick.Add(time.Second)
		if err := os.Chtimes(filepath.Join(dir, name), tick, tick); err != nil {
			t.Fatal(err)
		}
	}

	a := fp()
	if a == "" || fp() != a {
		t.Fatal("an unchanged worktree must keep one non-empty fingerprint")
	}
	steps := []struct {
		what string
		do   func()
	}{
		{"edit a file that is already modified", func() { write(t, dir, "keep.go", "package a\n\nfunc A() int { return 22 }\n"); bump("keep.go") }},
		{"new file in an untracked dir", func() { write(t, dir, "notes/second.md", "x\n") }},
		{"edit an untracked file", func() { write(t, dir, "notes/new.md", "# fresh\nchanged\n"); bump("notes/new.md") }},
		{"delete a tracked file", func() { _ = os.Remove(filepath.Join(dir, "committed.go")) }},
		{"commit", func() { gitT(t, dir, "add", "-A"); gitT(t, dir, "commit", "-q", "-m", "more") }},
	}
	prev := a
	for _, s := range steps {
		s.do()
		now := fp()
		if now == prev {
			t.Errorf("%s: fingerprint did not change", s.what)
		}
		prev = now
	}

	write(t, dir, ".gitignore", "build/\n")
	gitT(t, dir, "add", ".gitignore")
	gitT(t, dir, "commit", "-q", "-m", "ignore")
	before := fp()
	write(t, dir, "build/out.o", "object")
	if fp() != before {
		t.Error("a gitignored file changed the fingerprint; the panel never lists it")
	}

	if _, err := Fingerprint(ctx, t.TempDir()); !errors.Is(err, ErrNotARepo) {
		t.Errorf("not a repo: err = %v", err)
	}
}

// fakeFP is a fingerprint source the test moves by hand.
type fakeFP struct {
	mu    sync.Mutex
	val   map[string]string
	err   map[string]error
	calls map[string]int
}

func newFakeFP() *fakeFP {
	return &fakeFP{val: map[string]string{}, err: map[string]error{}, calls: map[string]int{}}
}

func (f *fakeFP) set(p, v string) { f.mu.Lock(); f.val[p] = v; f.mu.Unlock() }

func (f *fakeFP) fp(_ context.Context, p string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[p]++
	return f.val[p], f.err[p]
}

type told struct {
	mu sync.Mutex
	n  map[string]int
}

func (t *told) note(p string) { t.mu.Lock(); t.n[p]++; t.mu.Unlock() }
func (t *told) get(p string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n[p]
}

func newWatched(t *testing.T) (*Watcher, *fakeFP, *told) {
	f := newFakeFP()
	w := NewWatcher(f.fp, 10*time.Minute, 10*time.Second)
	got := &told{n: map[string]int{}}
	w.SetNotify(got.note)
	return w, f, got
}

func TestWatcherTellsOnceWhenAChangeSettles(t *testing.T) {
	w, f, got := newWatched(t)
	ctx, t0 := context.Background(), time.Unix(1_000_000, 0)
	f.set("p1", "a")
	w.Touch("p1", "a", t0)
	w.Poll(ctx, t0.Add(2*time.Second))
	if got.get("p1") != 0 {
		t.Fatal("told with nothing changed")
	}
	f.set("p1", "b")
	w.Poll(ctx, t0.Add(4*time.Second)) // seen, still settling
	if got.get("p1") != 0 {
		t.Fatal("told while the change may still be moving; diff_changed is debounced")
	}
	w.Poll(ctx, t0.Add(6*time.Second)) // stable: tell
	w.Poll(ctx, t0.Add(8*time.Second)) // nothing new
	if n := got.get("p1"); n != 1 {
		t.Fatalf("told %d time(s) for one settled change, want 1", n)
	}
}

func TestWatcherTellsAContinuousChangeAtMaxWait(t *testing.T) {
	w, f, got := newWatched(t)
	ctx, t0 := context.Background(), time.Unix(1_000_000, 0)
	w.Touch("p1", "v0", t0)
	for i := 1; i <= 6; i++ { // a build rewriting files every 2s for 12s
		f.set("p1", "v"+string(rune('0'+i)))
		w.Poll(ctx, t0.Add(time.Duration(2*i)*time.Second))
	}
	if n := got.get("p1"); n != 1 {
		t.Fatalf("told %d time(s) in 12s of constant change with a 10s max wait, want 1 "+
			"(never telling leaves the panel stale; telling every tick floods it)", n)
	}
}

func TestWatcherSeedSeesAChangeBeforeTheFirstPoll(t *testing.T) {
	w, f, got := newWatched(t)
	ctx, t0 := context.Background(), time.Unix(1_000_000, 0)
	w.Touch("p1", "as-read", t0) // the panel's diff_files saw this state
	f.set("p1", "edited-right-after")
	w.Poll(ctx, t0.Add(2*time.Second))
	w.Poll(ctx, t0.Add(4*time.Second))
	if got.get("p1") != 1 {
		t.Error("a change between diff_files and the first poll was never told")
	}
}

func TestWatcherStopsAtTheLeaseAndOnErrors(t *testing.T) {
	w, f, got := newWatched(t)
	ctx, t0 := context.Background(), time.Unix(1_000_000, 0)
	f.set("p1", "a")
	f.set("gone", "a")
	w.Touch("p1", "a", t0)
	w.Touch("gone", "a", t0)
	f.err["gone"] = ErrPaneGone
	w.Poll(ctx, t0.Add(time.Second))
	if ws := w.Watching(); len(ws) != 1 || ws[0] != "p1" {
		t.Fatalf("watching %v after the pane went away, want [p1]", ws)
	}

	w.Touch("p1", "", t0.Add(5*time.Minute)) // a later read extends the lease
	f.set("p1", "b")
	w.Poll(ctx, t0.Add(14*time.Minute))
	w.Poll(ctx, t0.Add(14*time.Minute+2*time.Second))
	if got.get("p1") != 1 {
		t.Fatal("an extended lease stopped early")
	}
	calls := f.calls["p1"]
	w.Poll(ctx, t0.Add(16*time.Minute))
	if len(w.Watching()) != 0 || f.calls["p1"] != calls {
		t.Error("a pane was still polled after its lease ran out; nobody is looking at it")
	}
	if got.get("gone") != 0 {
		t.Error("a pane that could not be read was told as changed")
	}
	w.Poll(ctx, t0.Add(17*time.Minute))
	if f.calls["never"] != 0 {
		t.Error("an untouched pane was polled")
	}
}

func TestWatcherRunPollsUntilItsContextEnds(t *testing.T) {
	w, f, got := newWatched(t)
	w.lease = time.Hour
	f.set("p1", "a")
	w.Touch("p1", "a", time.Now())
	f.set("p1", "b")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx, 5*time.Millisecond); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for got.get("p1") == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
	if got.get("p1") != 1 {
		t.Errorf("Run told %d time(s), want 1", got.get("p1"))
	}
}
