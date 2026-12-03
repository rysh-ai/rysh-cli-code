// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"sync"
	"time"
)

// trailingDebounce coalesces bursts of calls into one fire after the burst:
// fire runs once wait after the last Trigger, and at the latest maxWait after
// the first Trigger of a burst, so a burst that never pauses (a held key) still
// fires about once per maxWait. fire runs on a timer goroutine. Safe for
// concurrent use.
type trailingDebounce struct {
	wait, maxWait time.Duration
	fire          func()
	clock         debounceClock

	mu    sync.Mutex
	timer debounceTimer
	first time.Time // first Trigger of the pending burst; zero when idle
	gen   uint64    // bumps on every (re)arm and Stop, so a stale timer does nothing
}

// debounceTimer and debounceClock are the time source: the real one in use, a
// fake one in tests, so they never depend on how fast the machine schedules.
type debounceTimer interface{ Stop() bool }

type debounceClock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) debounceTimer
}

type realDebounceClock struct{}

func (realDebounceClock) Now() time.Time { return time.Now() }
func (realDebounceClock) AfterFunc(d time.Duration, f func()) debounceTimer {
	return time.AfterFunc(d, f)
}

func newTrailingDebounce(wait, maxWait time.Duration, fire func()) *trailingDebounce {
	return newTrailingDebounceClock(wait, maxWait, fire, realDebounceClock{})
}

func newTrailingDebounceClock(wait, maxWait time.Duration, fire func(), clock debounceClock) *trailingDebounce {
	return &trailingDebounce{wait: wait, maxWait: maxWait, fire: fire, clock: clock}
}

// Trigger (re)arms the timer.
func (d *trailingDebounce) Trigger() {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clock.Now()
	if d.first.IsZero() {
		d.first = now
	}
	delay := d.wait
	if left := d.maxWait - now.Sub(d.first); left < delay {
		delay = left
	}
	if delay < 0 {
		delay = 0
	}
	if d.timer != nil {
		d.timer.Stop()
	}
	d.gen++
	gen := d.gen
	d.timer = d.clock.AfterFunc(delay, func() {
		d.mu.Lock()
		if gen != d.gen {
			d.mu.Unlock()
			return
		}
		d.first = time.Time{}
		d.timer = nil
		d.mu.Unlock()
		d.fire()
	})
}

// Stop drops a pending fire.
func (d *trailingDebounce) Stop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.first = time.Time{}
	d.gen++
}
