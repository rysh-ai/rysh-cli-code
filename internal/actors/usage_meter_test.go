// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

type meterSink struct {
	sent      []string // "pane key=value"
	scheduled []time.Duration
	fire      []func()
}

func (m *meterSink) send(pane, key, val string) { m.sent = append(m.sent, pane+" "+key+"="+val) }
func (m *meterSink) schedule(d time.Duration, fn func()) {
	m.scheduled = append(m.scheduled, d)
	m.fire = append(m.fire, fn)
}
func (m *meterSink) has(s string) bool {
	for _, x := range m.sent {
		if x == s {
			return true
		}
	}
	return false
}

func newMeterActor(t *testing.T, now *time.Time) (*UsageActor, *meterSink) {
	t.Helper()
	u := NewUsageActor("s", nil, nil)
	sink := &meterSink{}
	u.meterNow = func() time.Time { return *now }
	u.meterSend = sink.send
	u.meterSchedule = sink.schedule
	return u, sink
}

func rec(pane, model string, in, out, cacheRead int, ts time.Time) *msg.MsgUsageRecord {
	return &msg.MsgUsageRecord{PaneID: pane, Model: model, InTokens: in, OutTokens: out, CacheRead: cacheRead, TS: ts, CostMicroUSD: 1500}
}

func TestMeterPublishesContextCostAndBudget(t *testing.T) {
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	u, sink := newMeterActor(t, &now)
	u.ceilings["p1"] = 100_000
	u.ingest(rec("p1", "claude-opus-5-5", 1000, 200, 49_000, now))
	for _, want := range []string{
		"p1 meter.context_tokens=50000",
		"p1 meter.context_window=200000",
		"p1 meter.context_pct=25",
		"p1 meter.tokens_today=50200",
		"p1 meter.cost_today_micro_usd=1500",
		"p1 meter.budget_tokens=100000",
		"p1 meter.budget_pct=50",
	} {
		if !sink.has(want) {
			t.Errorf("missing %q in %v", want, sink.sent)
		}
	}
}

func TestMeterUnknownModelHasNoPercent(t *testing.T) {
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	u, sink := newMeterActor(t, &now)
	u.ingest(rec("p1", "some-new-model", 1000, 10, 0, now))
	for _, s := range sink.sent {
		if strings.Contains(s, "meter.context_pct=") && !strings.HasSuffix(s, "=") ||
			strings.Contains(s, "meter.context_window=") && !strings.HasSuffix(s, "=") {
			t.Errorf("a guessed window for an unknown model: %q", s)
		}
		if strings.Contains(s, "meter.budget_") && !strings.HasSuffix(s, "=") {
			t.Errorf("a budget for a pane without one: %q", s)
		}
	}
	if !sink.has("p1 meter.context_tokens=1000") {
		t.Errorf("context tokens missing: %v", sink.sent)
	}
}

func TestMeterDebouncesAndTheLastValueLands(t *testing.T) {
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	u, sink := newMeterActor(t, &now)
	u.ingest(rec("p1", "claude-opus-5-5", 1000, 0, 0, now))
	n := len(sink.sent)
	now = now.Add(500 * time.Millisecond)
	u.ingest(rec("p1", "claude-opus-5-5", 3000, 0, 0, now))
	now = now.Add(500 * time.Millisecond)
	u.ingest(rec("p1", "claude-opus-5-5", 7000, 0, 0, now))
	if len(sink.sent) != n {
		t.Fatalf("published inside the 2 s window: %v", sink.sent[n:])
	}
	if len(sink.scheduled) != 1 || sink.scheduled[0] != 1500*time.Millisecond {
		t.Fatalf("scheduled = %v, want one flush in 1.5 s", sink.scheduled)
	}
	now = now.Add(1500 * time.Millisecond)
	sink.fire[0]()
	u.flushMeter("p1")
	if !sink.has("p1 meter.context_tokens=7000") {
		t.Errorf("the last value did not land: %v", sink.sent)
	}
	// Another pane is not held back by p1's window.
	u.ingest(rec("p2", "claude-opus-5-5", 10, 0, 0, now))
	if !sink.has("p2 meter.context_tokens=10") {
		t.Errorf("p2 was debounced by p1: %v", sink.sent)
	}
}

func TestMeterKeysAreReserved(t *testing.T) {
	for _, k := range []string{"meter.context_pct", "meter.cost_today_micro_usd", "meter.anything"} {
		if metaKeyReserved(k) == "" {
			t.Errorf("%s is not reserved: an agent in the pane could fake its own meter", k)
		}
	}
}
