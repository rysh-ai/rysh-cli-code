// SPDX-License-Identifier: Apache-2.0

package actors

// security-lead ledger 242 (N3a audit): every pane_tail relay is recorded in a
// durable, append-only JetStream stream in the proxy audit's form, metadata
// only; a record that cannot be written refuses the relay.

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

func sampleTail() tools.PaneTailAudit {
	return tools.PaneTailAudit{PaneID: "a1b2c3d4e5f6", Lines: 20, Bytes: 812, Redacted: 2, Withheld: 1, Truncated: true}
}

func TestPaneTailAuditIsDurableAcrossARestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "js")
	nc, ns := startJetStreamNATS(t, dir)
	log := newPaneTailAuditLog(nc, "sess-1")
	if err := log.Append("assistant", "telegram", sampleTail()); err != nil {
		t.Fatalf("append: %v", err)
	}
	nc.Close()
	ns.Shutdown()
	ns.WaitForShutdown()

	nc2, _ := startJetStreamNATS(t, dir) // the daemon comes back
	recs, err := newPaneTailAuditLog(nc2, "sess-1").Records(10)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("%d records after the restart, want 1", len(recs))
	}
	r := recs[0]
	if r.Humanoid != "assistant" || r.Channel != "telegram" || r.PaneID != "a1b2c3d4e5f6" ||
		r.Lines != 20 || r.Bytes != 812 || r.Redacted != 2 || r.Withheld != 1 || !r.Truncated || r.Time.IsZero() {
		t.Fatalf("record %+v", r)
	}
}

// The stored record holds metadata only: exactly these keys, no content.
func TestPaneTailAuditRecordIsMetadataOnly(t *testing.T) {
	nc, _ := startJetStreamNATS(t, filepath.Join(t.TempDir(), "js"))
	log := newPaneTailAuditLog(nc, "sess-1")
	if err := log.Append("assistant", "telegram", sampleTail()); err != nil {
		t.Fatal(err)
	}
	js, _ := nc.JetStream()
	m, err := js.GetMsg(paneTailAuditStream("sess-1"), 1)
	if err != nil {
		t.Fatal(err)
	}
	var env msg.NATSEnvelope
	if err := json.Unmarshal(m.Data, &env); err != nil || env.TypeTag != msg.TagPaneTailAudit {
		t.Fatalf("not an envelope of %s: %v %q", msg.TagPaneTailAudit, err, env.TypeTag)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(env.Payload, &keys); err != nil {
		t.Fatal(err)
	}
	var got []string
	for k := range keys {
		got = append(got, k)
	}
	sort.Strings(got)
	want := "bytes,channel,humanoid,lines,pane_id,redacted,time,truncated,withheld"
	if strings.Join(got, ",") != want {
		t.Fatalf("stored keys %v, want exactly %s", got, want)
	}
	// Append-only: the stream refuses deletes and purges.
	if info, err := js.StreamInfo(paneTailAuditStream("sess-1")); err != nil ||
		!info.Config.DenyDelete || !info.Config.DenyPurge || info.Config.Storage != nats.FileStorage {
		t.Fatalf("stream is not file-backed append-only: %+v %v", info, err)
	}
}

func TestPaneTailAuditFailsClosedWithoutJetStream(t *testing.T) {
	nc := startInProcessNATS(t) // no JetStream
	if err := newPaneTailAuditLog(nc, "sess-1").Append("assistant", "telegram", sampleTail()); err == nil {
		t.Fatal("append without JetStream reported success")
	}
	if err := newPaneTailAuditLog(nil, "sess-1").Append("assistant", "telegram", sampleTail()); err == nil {
		t.Fatal("append without a connection reported success")
	}
}

// The humanoid's audit hook is the durable write: its error reaches the tool,
// which then refuses the relay.
func TestHumanoidPaneTailAuditReportsAWriteFailure(t *testing.T) {
	h := &HumanoidActor{name: "assistant", tailAudit: newPaneTailAuditLog(startInProcessNATS(t), "sess-1")}
	h.setTailGrant(tailGrant{pane: "a1b2c3d4e5f6", channel: "telegram"})
	if err := h.auditPaneTail(sampleTail()); err == nil {
		t.Fatal("a failed audit write was not reported")
	}

	nc, _ := startJetStreamNATS(t, filepath.Join(t.TempDir(), "js"))
	h.tailAudit = newPaneTailAuditLog(nc, "sess-1")
	if err := h.auditPaneTail(sampleTail()); err != nil {
		t.Fatalf("audit with JetStream: %v", err)
	}
	recs, _ := h.tailAudit.Records(10)
	if len(recs) != 1 || recs[0].Channel != "telegram" {
		t.Fatalf("records %+v", recs)
	}
}
