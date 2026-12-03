// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// cli-core second read (CF, MEDIUM): task labels go into JetStream KV keys,
// which NATS restricts to [-/_=.a-zA-Z0-9]. The default label 'claude:<id>'
// and a user label like 'fix login' must still be persisted and come back
// after a daemon restart.

var natsKeyRE = regexp.MustCompile(`^[-/_=.a-zA-Z0-9]+$`) // nats.go kv.go validKeyRe

// strictMemKV refuses an invalid key the way JetStream KV does.
type strictMemKV struct {
	nats.KeyValue
	data map[string][]byte
}

func (m *strictMemKV) Put(key string, value []byte) (uint64, error) {
	if !natsKeyRE.MatchString(key) {
		return 0, nats.ErrInvalidKey
	}
	m.data[key] = append([]byte(nil), value...)
	return 1, nil
}
func (m *strictMemKV) Get(key string) (nats.KeyValueEntry, error) {
	v, ok := m.data[key]
	if !ok {
		return nil, nats.ErrKeyNotFound
	}
	return &paneMetaMemEntry{value: v}, nil
}
func (m *strictMemKV) Keys(_ ...nats.WatchOpt) ([]string, error) {
	var ks []string
	for k := range m.data {
		ks = append(ks, k)
	}
	return ks, nil
}
func (m *strictMemKV) Delete(key string, _ ...nats.DeleteOpt) error { delete(m.data, key); return nil }

func TestUsageTaskLabelsSurviveARestart(t *testing.T) {
	kv := &strictMemKV{data: map[string][]byte{}}
	u := newTestUsageActor()
	u.kv = kv
	tasks := []string{"claude:3f2a9c1e-7b4d-4e8a-9c0f-1a2b3c4d5e6f", "fix login", "a/b", "émoji ✓"}
	for _, task := range tasks {
		u.ingest(&msg.MsgUsageRecord{PaneID: "p", Task: task, Seat: "worker", Model: "claude-sonnet-4-6", InTokens: 100, TS: time.Now()})
	}
	u.flushAll()
	for k := range kv.data {
		if strings.Contains(k, "claude:") || strings.Contains(k, " ") {
			t.Errorf("raw label in a KV key: %q", k)
		}
	}
	// Restart: a fresh ledger restored from the same bucket.
	r := newTestUsageActor()
	r.kv = kv
	r.restoreFromKV()
	snap := r.snapshot("today")
	got := byKey(snap.ByTask)
	seats := byKey(snap.ByTaskSeat)
	for _, task := range tasks {
		if got[task].Calls != 1 {
			t.Errorf("task %q after restart: %+v (want 1 call)", task, got[task])
		}
		if s := seats[task+"/worker"]; s.Calls != 1 || s.Label != "worker" {
			t.Errorf("task seat %q after restart: %+v", task+"/worker", s)
		}
	}
}

func TestUsageLabelCutsOnARuneBoundary(t *testing.T) {
	long := strings.Repeat("a", 63) + "€" // 66 bytes
	if got := usageLabel(long); got != strings.Repeat("a", 63) {
		t.Fatalf("usageLabel = %q (%d bytes), want 63 a's (no split rune)", got, len(got))
	}
}
