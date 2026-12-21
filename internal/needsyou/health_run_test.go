// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// healthTab is one local agent pane with an open turn whose last output was at.
func healthTab(paneID string, at time.Time) domain.TabSnapshot {
	return tabWith("t1", domain.PaneSnapshot{ID: paneID, GivenName: "builder", Meta: map[string]string{
		domain.PaneMetaHealthTurn: "open",
		domain.PaneMetaHealthLast: strconv.FormatInt(at.UnixMilli(), 10),
	}})
}

// takeSink is a recordSink that refuses some events, like the push sinks.
type takeSink struct {
	recordSink
	refuse string
}

func (s *takeSink) Takes(event string) bool { return event != s.refuse }

// A pane goes quiet with no layout change at all: the tick still looks, raises
// it once as a health alert, and a sink that does not take health gets nothing.
func TestRunRaisesAStuckPaneOnTheTick(t *testing.T) {
	f := &fakeSession{}
	all, push := &recordSink{}, &takeSink{refuse: EventHealth}
	f.set(healthTab("p1", time.Now()))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = Run(ctx, f, Options{Session: "work", Host: "devbox", After: time.Hour, Cooldown: time.Hour,
			Tick: 20 * time.Millisecond, Sinks: []Sink{all, push}, Health: HealthConfig{NoOutput: 150 * time.Millisecond}})
	}()
	waitFor(t, "health alert", func() bool { return len(all.alerts()) == 1 })
	got := all.alerts()[0]
	if got.Event != EventHealth || got.Reason != HealthStuck || got.PaneID != "p1" || got.PaneName != "builder" || got.Session != "work" {
		t.Fatalf("alert = %+v", got)
	}
	time.Sleep(150 * time.Millisecond)
	if n := len(all.alerts()); n != 1 {
		t.Fatalf("%d alerts for one raise", n)
	}
	if n := len(push.alerts()); n != 0 {
		t.Fatalf("sink that does not take health got %d", n)
	}
}

// With the alarm off nothing is raised, however quiet the pane.
func TestRunHealthOffRaisesNothing(t *testing.T) {
	f := &fakeSession{}
	all := &recordSink{}
	f.set(healthTab("p1", time.Now().Add(-time.Hour)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = Run(ctx, f, Options{Session: "work", After: time.Hour, Cooldown: time.Hour, Tick: 20 * time.Millisecond, Sinks: []Sink{all}})
	}()
	time.Sleep(200 * time.Millisecond)
	if n := len(all.alerts()); n != 0 {
		t.Fatalf("health off: %d alerts", n)
	}
}

// The push sinks reach a phone through rysh.ai, whose notify kinds are
// needs_you and done: they do not take health (AGENT-HEALTH stays local).
func TestPushSinksDoNotTakeHealth(t *testing.T) {
	for _, s := range []eventTaker{&PushSink{}, &AccountPushSink{}} {
		if s.Takes(EventHealth) {
			t.Errorf("%T takes health", s)
		}
		if !s.Takes(EventNeedsYou) || !s.Takes(EventDone) {
			t.Errorf("%T refuses needs_you or done", s)
		}
	}
}

// The text names the pane and the reason word, nothing from its screen.
func TestHealthAlertText(t *testing.T) {
	for reason, want := range map[string]string{
		HealthStuck: "rysh: builder looks stuck (no output) — session work on devbox",
		HealthLoop:  "rysh: builder looks stuck (repeating a tool call) — session work on devbox",
		HealthIdle:  "rysh: builder is idle — session work on devbox",
	} {
		a := Alert{Event: EventHealth, Session: "work", Host: "devbox", PaneName: "builder", Reason: reason}
		if got := a.Text(); got != want {
			t.Errorf("%s: %q, want %q", reason, got, want)
		}
	}
}
