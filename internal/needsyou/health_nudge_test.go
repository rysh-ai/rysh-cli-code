// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
)

type nudgeRecord struct {
	mu  sync.Mutex
	got []string
	n   []Nudge
}

func (r *nudgeRecord) send(paneID string, n Nudge) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got, r.n = append(r.got, paneID), append(r.n, n)
	return nil
}

func (r *nudgeRecord) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.got) }

func runHealth(t *testing.T, cfg HealthConfig, nudge func(string, Nudge) error) *recordSink {
	t.Helper()
	f := &fakeSession{}
	all := &recordSink{}
	f.set(healthTab("p1", time.Now()))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		_ = Run(ctx, f, Options{Session: "work", After: time.Hour, Cooldown: time.Hour, Tick: 20 * time.Millisecond,
			Sinks: []Sink{all}, Health: cfg, Nudge: nudge})
	}()
	waitFor(t, "health alert", func() bool { return len(all.alerts()) == 1 })
	return all
}

// Restart allowed: a stuck pane gets one nudge, interrupt + "continue".
func TestRunNudgesAStuckPaneWhenAllowed(t *testing.T) {
	r := &nudgeRecord{}
	runHealth(t, HealthConfig{NoOutput: 150 * time.Millisecond, Restart: true}, r.send)
	waitFor(t, "nudge", func() bool { return r.count() == 1 })
	time.Sleep(150 * time.Millisecond)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.got) != 1 || r.got[0] != "p1" || r.n[0] != (Nudge{Interrupt: true, Text: "continue"}) {
		t.Fatalf("nudges = %q %+v, want one to p1", r.got, r.n)
	}
}

// Restart off (the default): the alert goes out, no nudge is ever sent.
func TestRunNeverNudgesWhenRestartIsOff(t *testing.T) {
	r := &nudgeRecord{}
	runHealth(t, HealthConfig{NoOutput: 150 * time.Millisecond}, r.send)
	time.Sleep(200 * time.Millisecond)
	if n := r.count(); n != 0 {
		t.Fatalf("restart off: %d nudges", n)
	}
}

// An idle agent is at its prompt with no turn: "continue" would start work no
// one asked for, so it is never nudged.
func TestRestartPlanRefusesIdle(t *testing.T) {
	h := NewHealth(HealthConfig{Idle: time.Minute, Restart: true})
	if _, err := h.RestartPlan(HealthAlert{ID: "p1", Reason: HealthIdle}); !errors.Is(err, ErrRestartNotAllowed) {
		t.Fatalf("idle: err = %v, want ErrRestartNotAllowed", err)
	}
	for _, r := range []string{HealthStuck, HealthLoop} {
		if _, err := h.RestartPlan(HealthAlert{ID: "p1", Reason: r}); err != nil {
			t.Fatalf("%s: %v", r, err)
		}
	}
}

// The keys: Escape, the text, Enter; never ctrl+u.
func TestNudgeKeys(t *testing.T) {
	got := NudgeKeys(Nudge{Interrupt: true, Text: "continue"})
	want := [][]byte{{0x1b}, []byte("continue"), []byte("\r")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %q, want %q", got, want)
	}
	if got := NudgeKeys(Nudge{Text: "continue"}); len(got) != 2 {
		t.Fatalf("no interrupt: keys = %q, want text + Enter", got)
	}
	for _, k := range got {
		if bytes.IndexByte(k, 0x15) >= 0 {
			t.Fatalf("keys carry ctrl+u: %q", got)
		}
	}
}
