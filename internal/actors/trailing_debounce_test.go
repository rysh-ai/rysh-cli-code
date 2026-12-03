// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// fakeDebounceClock is a manual clock: timers fire only inside Advance, in
// time order, on the caller's goroutine.
type fakeDebounceClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeDebounceTimer
}

type fakeDebounceTimer struct {
	c          *fakeDebounceClock
	at         time.Time
	f          func()
	done, stop bool
}

func newFakeDebounceClock() *fakeDebounceClock {
	return &fakeDebounceClock{now: time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)}
}

func (c *fakeDebounceClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeDebounceClock) AfterFunc(d time.Duration, f func()) debounceTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeDebounceTimer{c: c, at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return t
}

func (t *fakeDebounceTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := !t.done && !t.stop
	t.stop = true
	return was
}

// Advance moves the clock forward by d, firing each due timer at its own time.
func (c *fakeDebounceClock) Advance(d time.Duration) {
	c.mu.Lock()
	target := c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		var next *fakeDebounceTimer
		for _, t := range c.timers {
			if !t.done && !t.stop && !t.at.After(target) && (next == nil || t.at.Before(next.at)) {
				next = t
			}
		}
		if next == nil {
			c.now = target
			c.mu.Unlock()
			return
		}
		c.now, next.done = next.at, true
		c.mu.Unlock()
		next.f()
	}
}

// pending counts timers that could still fire.
func (c *fakeDebounceClock) pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if !t.done && !t.stop {
			n++
		}
	}
	return n
}

func TestTrailingDebounce_BurstFiresOnceAfter(t *testing.T) {
	var n atomic.Int64
	clock := newFakeDebounceClock()
	d := newTrailingDebounceClock(80*time.Millisecond, time.Second, func() { n.Add(1) }, clock)
	for i := 0; i < 10; i++ {
		d.Trigger()
		clock.Advance(10 * time.Millisecond)
	}
	if n.Load() != 0 {
		t.Fatal("fired during the burst")
	}
	clock.Advance(80 * time.Millisecond)
	if got := n.Load(); got != 1 {
		t.Fatalf("fires after the burst = %d, want 1", got)
	}
	clock.Advance(200 * time.Millisecond)
	if got := n.Load(); got != 1 {
		t.Fatalf("fires = %d, want 1", got)
	}
}

// A burst that never pauses still fires about once per maxWait, and once more
// at its end.
func TestTrailingDebounce_MaxWaitDuringEndlessBurst(t *testing.T) {
	var n atomic.Int64
	clock := newFakeDebounceClock()
	d := newTrailingDebounceClock(100*time.Millisecond, 250*time.Millisecond, func() { n.Add(1) }, clock)
	for elapsed := time.Duration(0); elapsed < 1100*time.Millisecond; elapsed += 20 * time.Millisecond {
		d.Trigger()
		clock.Advance(20 * time.Millisecond)
	}
	during := n.Load()
	if during < 3 || during > 5 {
		t.Fatalf("fires during a 1.1 s burst with maxWait 250 ms = %d, want 3-5", during)
	}
	clock.Advance(100 * time.Millisecond)
	if got := n.Load(); got != during+1 {
		t.Fatalf("fires after the burst = %d, want %d (the final fire)", got, during+1)
	}
}

func TestTrailingDebounce_StopDropsPending(t *testing.T) {
	var n atomic.Int64
	clock := newFakeDebounceClock()
	d := newTrailingDebounceClock(50*time.Millisecond, time.Second, func() { n.Add(1) }, clock)
	d.Trigger()
	d.Stop()
	clock.Advance(150 * time.Millisecond)
	if n.Load() != 0 {
		t.Fatal("a stopped debounce fired")
	}
}

// R8: ten focus changes in quick succession send one watch note, carrying the
// final set.
func TestMirrorWatchNotes_Debounced(t *testing.T) {
	nc := startInProcessNATS(t)
	r := &MirrorTabListenerActor{
		shareID: "s", workspace: "w", remoteNC: nc, connected: true,
		vterms: map[string]*mirrorPaneVTerm{}, outputSubs: map[string]*nats.Subscription{},
		subscriberID: "sub-1",
	}
	clock := newFakeDebounceClock()
	r.watchNotes = newTrailingDebounceClock(60*time.Millisecond, time.Second, r.publishWatchSet, clock)
	t.Cleanup(r.watchNotes.Stop)

	var notes atomic.Int64
	var last atomic.Value
	sub, err := nc.Subscribe("ws.w.share.s.subscriber", func(m *nats.Msg) {
		notes.Add(1)
		last.Store(string(m.Data))
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	_ = nc.Flush()

	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("p%d", i)
		r.applyWatchSet([]string{p}, []string{p})
	}
	if got := notes.Load(); got != 0 {
		t.Fatalf("a watch note went out during the burst (%d)", got)
	}
	clock.Advance(60 * time.Millisecond)
	if p := clock.pending(); p != 0 {
		t.Fatalf("%d fire(s) still pending after the burst; want exactly one, done", p)
	}
	waitTrue(t, "one watch note", func() bool { return notes.Load() >= 1 })
	_ = nc.Flush()
	if got := notes.Load(); got != 1 {
		t.Fatalf("watch notes = %d, want 1", got)
	}
	var note struct {
		Action  string   `json:"action"`
		PaneIDs []string `json:"pane_ids"`
	}
	if err := json.Unmarshal([]byte(last.Load().(string)), &note); err != nil {
		t.Fatal(err)
	}
	if note.Action != "watch" || len(note.PaneIDs) != 1 || note.PaneIDs[0] != "p9" {
		t.Fatalf("note = %+v, want the final set [p9]", note)
	}
}
