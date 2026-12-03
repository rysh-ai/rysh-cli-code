// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	sharedmsg "github.com/rysh-ai/rysh-cli-shared/msg"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// GW-FWD (founder-tools 11-14; server-core's contract): a daemon's usage
// batches reach the server only if they go out on the UPSTREAM connection,
// as a plain PUB to the unprefixed ws.<workspace>.gateway.usage (the proxy's
// client ACL allows "ws.<id>." only). Until the upstream is connected a batch
// stays pending. Seq rises across a restart, so the server's (daemon_id, seq)
// seen-set never takes a restarted daemon's batches for replays.

func upstreamNATS(t *testing.T) *nats.Conn {
	t.Helper()
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats not ready")
	}
	t.Cleanup(srv.Shutdown)
	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	return nc
}

func TestUsageBatchesGoUpstreamUnprefixed(t *testing.T) {
	up := upstreamNATS(t)
	got := make(chan *nats.Msg, 4)
	sub, err := up.Subscribe(">", func(m *nats.Msg) { got <- m })
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	_ = up.Flush()

	c := newClient(t, &upstreamStub{now: time.Unix(1_700_000_000, 0)}, "0123456789abcdef0123456789abcdef")
	c.Record(msg.MsgUsageRecord{PaneID: "p1", Provider: "anthropic", InTokens: 10, OutTokens: 5})
	c.Flush()
	if n := c.pendingCount(); n != 1 {
		t.Fatalf("with no upstream yet the batch must stay pending, pending=%d", n)
	}

	c.SetUpstream(up)
	c.Flush()
	select {
	case m := <-got:
		if m.Subject != "ws.ws-1.gateway.usage" {
			t.Fatalf("subject %q, want the unprefixed ws.ws-1.gateway.usage", m.Subject)
		}
		if len(m.Header) != 0 {
			t.Fatalf("a plain PUB carries no headers: %v", m.Header)
		}
		var env msg.NATSEnvelope
		if err := json.Unmarshal(m.Data, &env); err != nil {
			t.Fatal(err)
		}
		var b sharedmsg.MsgGatewayUsageBatch
		if err := json.Unmarshal(env.Payload, &b); err != nil {
			t.Fatal(err)
		}
		if b.DaemonID != "0123456789abcdef0123456789abcdef" || b.WorkspaceID != "ws-1" || len(b.Rollups) != 1 || b.Rollups[0].InTokens != 10 {
			t.Fatalf("batch %+v", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no batch on the upstream connection")
	}
	if n := c.pendingCount(); n != 0 {
		t.Fatalf("pending after a good flush: %d", n)
	}
}

// A restarted daemon (same id) starts above the last seq it sent.
func TestSeqRisesAcrossARestart(t *testing.T) {
	up := upstreamNATS(t)
	var rec seqRecorder
	sub, err := up.Subscribe("ws.ws-1.gateway.usage", func(m *nats.Msg) {
		var env msg.NATSEnvelope
		var b sharedmsg.MsgGatewayUsageBatch
		if json.Unmarshal(m.Data, &env) == nil && json.Unmarshal(env.Payload, &b) == nil {
			rec.add(b.Seq)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	stub := &upstreamStub{now: time.Unix(1_700_000_000, 0)}
	for run := 0; run < 2; run++ {
		c := newClient(t, stub, "0123456789abcdef0123456789abcdef")
		c.SetUpstream(up)
		for i := 0; i < 2; i++ {
			c.Record(msg.MsgUsageRecord{PaneID: "p1", Provider: "anthropic", InTokens: 1})
			c.Flush()
		}
		stub.now = stub.now.Add(2 * time.Second) // the daemon restarts later
	}
	_ = up.Flush()
	deadline := time.Now().Add(3 * time.Second)
	for len(rec.snapshot()) < 4 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	seqs := rec.snapshot()
	if len(seqs) != 4 {
		t.Fatalf("seqs %v", seqs)
	}
	for i := 1; i < len(seqs); i++ {
		if seqs[i] <= seqs[i-1] {
			t.Fatalf("seq did not rise: %v", seqs)
		}
	}
}

// The client owns the upstream connection: Stop closes it, and one handed in
// after Stop is closed at once.
func TestStopClosesTheUpstreamConnection(t *testing.T) {
	up := upstreamNATS(t)
	c := newClient(t, newUpstreamStub(1_000_000), "d1")
	c.Start() // Stop waits for the loop Start runs
	c.SetUpstream(up)
	c.Stop()
	if !up.IsClosed() {
		t.Fatal("Stop left the upstream connection open")
	}
	late := upstreamNATS(t)
	c.SetUpstream(late)
	if !late.IsClosed() {
		t.Fatal("a connection handed in after Stop was kept")
	}
	select {
	case <-c.Stopped():
	default:
		t.Fatal("Stopped is not closed after Stop")
	}
}

// A clock that steps back across a restart (NTP, VM resume) must not repeat a
// seq: the server would drop that batch as a replay and the usage would be
// lost. The client keeps a high-water mark and starts above it.
func TestSeqStaysAboveTheLastOneWhenTheClockStepsBack(t *testing.T) {
	up := upstreamNATS(t)
	var rec seqRecorder
	sub, err := up.Subscribe("ws.ws-1.gateway.usage", func(m *nats.Msg) {
		var env msg.NATSEnvelope
		var b sharedmsg.MsgGatewayUsageBatch
		if json.Unmarshal(m.Data, &env) == nil && json.Unmarshal(env.Payload, &b) == nil {
			rec.add(b.Seq)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	seqFile := filepath.Join(t.TempDir(), "gateway", "seq-d1")
	stub := &upstreamStub{now: time.Unix(1_700_000_000, 0)}
	for run := 0; run < 2; run++ {
		c := newClient(t, stub, "0123456789abcdef0123456789abcdef")
		c.SetSeqFile(seqFile)
		c.SetUpstream(up)
		c.Record(msg.MsgUsageRecord{PaneID: "p1", Provider: "anthropic", InTokens: 1})
		c.Flush()
		stub.now = stub.now.Add(-time.Hour) // the clock steps back an hour
	}
	_ = up.Flush()
	deadline := time.Now().Add(3 * time.Second)
	for len(rec.snapshot()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	seqs := rec.snapshot()
	if len(seqs) != 2 || seqs[1] <= seqs[0] {
		t.Fatalf("seqs %v: the restarted client repeated or went below the last seq", seqs)
	}
}

// seqRecorder collects the seqs a NATS callback sees; the callback runs on
// its own goroutine, so every access is locked (release -race, 11-15).
type seqRecorder struct {
	mu   sync.Mutex
	seqs []int64
}

func (r *seqRecorder) add(v int64) {
	r.mu.Lock()
	r.seqs = append(r.seqs, v)
	r.mu.Unlock()
}

func (r *seqRecorder) snapshot() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.seqs...)
}
