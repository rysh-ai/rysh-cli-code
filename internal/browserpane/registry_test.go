// SPDX-License-Identifier: Apache-2.0

package browserpane

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeBrowser struct {
	closed atomic.Int32
}

func (f *fakeBrowser) Do(string, json.RawMessage) (json.RawMessage, string, error) {
	return nil, "", nil
}
func (f *fakeBrowser) Close() { f.closed.Add(1) }

// Design 120 S1: one browser per pane. The web pane and the headless agent
// executor acquire the same pane and get the SAME browser — one launch —
// so what a viewer watches is what the agent drives.
func TestAcquireSharesOneBrowserPerPane(t *testing.T) {
	r := New()
	var launches atomic.Int32
	fb := &fakeBrowser{}
	launch := func() (Browser, error) {
		launches.Add(1)
		time.Sleep(20 * time.Millisecond) // a second acquirer arrives mid-launch
		return fb, nil
	}
	var wg sync.WaitGroup
	leases := make([]*Lease, 2)
	errs := make([]error, 2)
	for i := range leases {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			leases[i], errs[i] = r.Acquire("p1", "default", launch)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
	}
	if n := launches.Load(); n != 1 {
		t.Fatalf("%d launches for one pane, want 1", n)
	}
	if leases[0].Browser() != leases[1].Browser() {
		t.Fatal("two acquirers of one pane got different browsers")
	}
	leases[0].Release()
	if fb.closed.Load() != 0 {
		t.Fatal("browser closed while a lease is still held")
	}
	leases[0].Release() // double release is a no-op
	if fb.closed.Load() != 0 {
		t.Fatal("a double release dropped the other holder's lease")
	}
	leases[1].Release()
	if fb.closed.Load() != 1 || r.Has("p1") {
		t.Fatalf("last release must close the browser once and forget the pane (closed=%d)", fb.closed.Load())
	}
}

func TestAcquireOtherProfileIsRefused(t *testing.T) {
	r := New()
	l, err := r.Acquire("p1", "work", func() (Browser, error) { return &fakeBrowser{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if _, err := r.Acquire("p1", "personal", func() (Browser, error) { return &fakeBrowser{}, nil }); !errors.Is(err, ErrOtherProfile) {
		t.Fatalf("acquire with another profile = %v, want ErrOtherProfile", err)
	}
}

func TestAcquireLaunchFailureIsSharedAndForgotten(t *testing.T) {
	r := New()
	boom := errors.New("no chromium")
	if _, err := r.Acquire("p1", "default", func() (Browser, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("launch error = %v, want %v", err, boom)
	}
	if r.Has("p1") {
		t.Fatal("a failed launch left the pane registered")
	}
	l, err := r.Acquire("p1", "default", func() (Browser, error) { return &fakeBrowser{}, nil })
	if err != nil {
		t.Fatalf("relaunch after a failure: %v", err)
	}
	l.Release()
}

// The control lock (design 120 "Take control"): the agent acts until a
// viewer takes control explicitly; input from a viewer without the lock is
// refused; the agent is refused visibly while a viewer holds it; another
// viewer cannot take it; release hands it back. Nothing expires on a timer.
func TestControlLock(t *testing.T) {
	r := New()

	if err := r.AgentMayAct("p1"); err != nil {
		t.Fatalf("agent with no viewer in control: %v", err)
	}
	if got := r.Controller("p1"); got != "agent" {
		t.Fatalf("Controller = %q, want agent", got)
	}
	if err := r.UserInput("p1", "dev-a"); err == nil || !strings.Contains(err.Error(), "take control") {
		t.Fatalf("input without the lock = %v, want a take-control refusal", err)
	}
	if got := r.Controller("p1"); got != "agent" {
		t.Fatalf("input without the lock changed the controller to %q", got)
	}
	if err := r.TakeControl("p1", "dev-a"); err != nil {
		t.Fatalf("take control: %v", err)
	}
	if err := r.TakeControl("p1", "dev-a"); err != nil {
		t.Fatalf("the holder taking control again: %v", err)
	}
	if got := r.Controller("p1"); got != "user:dev-a" {
		t.Fatalf("Controller = %q, want user:dev-a", got)
	}
	if err := r.UserInput("p1", "dev-a"); err != nil {
		t.Fatalf("holder input: %v", err)
	}
	if err := r.AgentMayAct("p1"); err == nil || !strings.Contains(err.Error(), "user control") {
		t.Fatalf("agent while a viewer holds control = %v, want a visible refusal", err)
	}
	if err := r.TakeControl("p1", "dev-b"); err == nil || !strings.Contains(err.Error(), "already taken") {
		t.Fatalf("a second viewer taking control while dev-a holds it = %v, want a refusal", err)
	}
	if err := r.UserInput("p1", "dev-b"); err == nil || !strings.Contains(err.Error(), "another viewer") {
		t.Fatalf("second viewer input = %v, want another-viewer refusal", err)
	}
	r.ReleaseControl("p1", "dev-b") // not the holder: no effect
	if got := r.Controller("p1"); got != "user:dev-a" {
		t.Fatalf("a non-holder released control: %q", got)
	}
	r.ReleaseControl("p1", "dev-a")
	if err := r.AgentMayAct("p1"); err != nil {
		t.Fatalf("agent after release: %v", err)
	}
	if err := r.TakeControl("p1", "dev-b"); err != nil {
		t.Fatalf("another viewer after release: %v", err)
	}
}

func TestWatchers(t *testing.T) {
	r := New()
	ua := r.Watch("p1", "dev-a")
	ub := r.Watch("p1", "dev-b")
	ua2 := r.Watch("p1", "dev-a") // two tabs of one device
	if got := r.Watchers("p1"); !reflect.DeepEqual(got, []string{"dev-a", "dev-b"}) {
		t.Fatalf("Watchers = %v", got)
	}
	ua()
	ua() // no-op
	if got := r.Watchers("p1"); !reflect.DeepEqual(got, []string{"dev-a", "dev-b"}) {
		t.Fatalf("one of two dev-a watches dropped both: %v", got)
	}
	ua2()
	ub()
	if got := r.Watchers("p1"); len(got) != 0 {
		t.Fatalf("watchers left: %v", got)
	}
}

// The agent-executor claim: the headless actor claims a pane while it runs, so
// the web server knows it must not execute that pane's agent requests too
// (one executor per pane).
func TestAgentExecutorClaim(t *testing.T) {
	r := New()
	if r.HasAgentExecutor("p1") {
		t.Fatal("claim before any executor")
	}
	release := r.ClaimAgentExecutor("p1")
	if !r.HasAgentExecutor("p1") || r.HasAgentExecutor("p2") {
		t.Fatal("claim not recorded per pane")
	}
	release()
	release() // no-op
	if r.HasAgentExecutor("p1") {
		t.Fatal("claim survived its release")
	}
}
