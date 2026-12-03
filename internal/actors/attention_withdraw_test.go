// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// C6 (sprint 0.2.18, boat-api; cli-core conditions 1-3): an interrupted turn's held approval is withdrawn as a
// refusal under ITS request id, so the waiting tool never runs (fail closed), the pane stops saying "needs you", a
// newer request is untouched, and a late answer to the withdrawn id changes nothing.

// withdrawRig is a pane on an in-process NATS with a subscription to its own approval.response subject.
func withdrawRig(t *testing.T) (*PaneActor, *msg.CodecRegistry, *nats.Subscription) {
	t.Helper()
	nc := startInProcessNATS(t)
	codecs := msg.DefaultCodecRegistry()
	p := &PaneActor{id: "withdraw-pane", pub: msg.NewNATSPublisher(nc, codecs)}
	resp, err := nc.SubscribeSync(msg.T("pane", p.id, "approval", "response"))
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	return p, codecs, resp
}

func TestWithdrawRefusesTheHeldRequestByIDAndClearsIt(t *testing.T) {
	p, codecs, resp := withdrawRig(t)
	r := struct {
		p      *PaneActor
		codecs *msg.CodecRegistry
	}{p, codecs}
	r.p.noteApprovalRequest(&msg.MsgApprovalRequest{RequestID: "req-1", Type: msg.ApprovalTypeDestructive})
	r.p.withdrawNativeApproval("interrupted")
	m, err := resp.NextMsg(time.Second)
	if err != nil {
		t.Fatal("no approval response published for the held request")
	}
	var env msg.NATSEnvelope
	if err := json.Unmarshal(m.Data, &env); err != nil {
		t.Fatal(err)
	}
	v, err := r.codecs.Decode(env.TypeTag, env.Payload)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := v.(*msg.MsgApprovalResponse)
	if !ok || got.RequestID != "req-1" || got.Decision != msg.DecisionNo {
		t.Fatalf("published %#v, want a refusal (no) for req-1", v)
	}
	if reason, _ := r.p.attn.effective(); reason != "" {
		t.Fatalf("attention %q after the withdraw, want none", reason)
	}
}

// The pane that held an approval knows its agent is mid-turn (it is waiting on that answer), so it also cancels
// the turn itself: the interrupt then stops the run even when the router's status read timed out (C6 run 3d).
func TestWithdrawAlsoCancelsTheTurnThatHeldIt(t *testing.T) {
	nc := startInProcessNATS(t)
	codecs := msg.DefaultCodecRegistry()
	p := &PaneActor{id: "withdraw-pane", pub: msg.NewNATSPublisher(nc, codecs)}
	turn, err := nc.SubscribeSync(ansaTurnSubject(p.id))
	if err != nil {
		t.Fatal(err)
	}
	_ = nc.Flush()
	p.noteApprovalRequest(&msg.MsgApprovalRequest{RequestID: "req-1", Type: msg.ApprovalTypeDestructive})
	p.withdrawNativeApproval("interrupted")
	m, err := turn.NextMsg(time.Second)
	if err != nil {
		t.Fatal("no cancel sent to the pane's own agent")
	}
	var env msg.NATSEnvelope
	_ = json.Unmarshal(m.Data, &env)
	if v, _ := codecs.Decode(env.TypeTag, env.Payload); func() bool { _, ok := v.(*msg.MsgAgenticCancel); return !ok }() {
		t.Fatalf("sent %s, want MsgAgenticCancel", env.TypeTag)
	}
	p.withdrawNativeApproval("interrupted") // nothing held now: no second cancel
	if _, err := turn.NextMsg(200 * time.Millisecond); err == nil {
		t.Fatal("a cancel was sent with nothing held")
	}
}

func TestWithdrawWithNothingHeldPublishesNothing(t *testing.T) {
	p, _, resp := withdrawRig(t)
	p.withdrawNativeApproval("interrupted")
	if _, err := resp.NextMsg(200 * time.Millisecond); err == nil {
		t.Fatal("a refusal was published with nothing held")
	}
}

func TestALateAnswerToAWithdrawnRequestLeavesTheNewerOne(t *testing.T) {
	p, _, _ := withdrawRig(t)
	r := struct{ p *PaneActor }{p}
	r.p.noteApprovalRequest(&msg.MsgApprovalRequest{RequestID: "old", Type: msg.ApprovalTypeDestructive})
	r.p.withdrawNativeApproval("interrupted")
	r.p.noteApprovalRequest(&msg.MsgApprovalRequest{RequestID: "new", Type: msg.ApprovalTypeDestructive})
	r.p.noteApprovalResponse(&msg.MsgApprovalResponse{RequestID: "old", Decision: msg.DecisionYes})
	if reason, _ := r.p.attn.effective(); reason != domain.AttentionReasonApproval || r.p.attn.nativeID != "new" {
		t.Fatalf("held %q (%q) after a late answer to the withdrawn id, want the newer request kept", r.p.attn.nativeID, reason)
	}
}
