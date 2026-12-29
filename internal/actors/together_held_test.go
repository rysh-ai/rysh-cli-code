// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SHARED-PANES A3 (root out/shared-panes/DESIGN.md §8, TG-11 data): a together
// request held after the local yes is live-only pane meta, for the app's
// share header. Like attention, it never persists.

func TestTogetherHeldIsLiveMetaOnly(t *testing.T) {
	r := newAttentionRig(t)
	until := time.Now().Add(5 * time.Minute).UnixMilli()
	r.p.applyTogetherHeld(&msg.MsgPaneTogetherHeld{PaneID: "attn-pane", RequestID: "r1", Until: until, On: true})
	r.expectDirty("held")
	m := liveMeta(r.p)
	if m[domain.PaneMetaApprovalTogether] != domain.ApprovalTogetherWaiting ||
		m[domain.PaneMetaApprovalTogetherUntil] != strconv.FormatInt(until, 10) {
		t.Fatalf("live meta %v, want approval.together waiting and its until", m)
	}
	if _, ok := m["approval.together.request_id"]; ok {
		t.Error("the request id is in the meta; only the two keys go out")
	}

	for k := range r.p.meta {
		if k == domain.PaneMetaApprovalTogether || k == domain.PaneMetaApprovalTogetherUntil {
			t.Fatalf("%q written to durable meta", k)
		}
	}
	for k := range r.p.buildSnapshot(true, true, true).Meta {
		if k == domain.PaneMetaApprovalTogether || k == domain.PaneMetaApprovalTogetherUntil {
			t.Fatalf("%q in the persisted snapshot", k)
		}
	}

	// an off for another request changes nothing
	r.p.applyTogetherHeld(&msg.MsgPaneTogetherHeld{PaneID: "attn-pane", RequestID: "other", On: false})
	if liveMeta(r.p)[domain.PaneMetaApprovalTogether] == "" {
		t.Fatal("an off for another request cleared it")
	}
	r.p.applyTogetherHeld(&msg.MsgPaneTogetherHeld{PaneID: "attn-pane", RequestID: "r1", On: false})
	r.expectDirty("ended")
	if v, ok := liveMeta(r.p)[domain.PaneMetaApprovalTogether]; ok {
		t.Fatalf("after the off: approval.together = %q, want none", v)
	}

	// a message for another pane is not this pane's
	r.p.applyTogetherHeld(&msg.MsgPaneTogetherHeld{PaneID: "other-pane", RequestID: "r2", Until: until, On: true})
	if _, ok := liveMeta(r.p)[domain.PaneMetaApprovalTogether]; ok {
		t.Fatal("another pane's message set the meta")
	}

	// a snapshot from an older build that carried the keys does not bring them back
	restored := &PaneActor{id: "attn-pane"}
	restored.RestoreState(domain.PaneSnapshot{ID: "attn-pane", Meta: map[string]string{
		"fleet.role":                         "worker",
		domain.PaneMetaApprovalTogether:      domain.ApprovalTogetherWaiting,
		domain.PaneMetaApprovalTogetherUntil: strconv.FormatInt(until, 10),
	}})
	if _, ok := liveMeta(restored)[domain.PaneMetaApprovalTogether]; ok {
		t.Fatal("RestoreState brought back a held together request")
	}
	if liveMeta(restored)["fleet.role"] != "worker" {
		t.Fatal("RestoreState dropped an unrelated meta key")
	}
}

// The bridge's Held hook reaches the pane on its own inbox, carrying no
// summary, decision or approver.
func TestTeamApprovalsHeldPublishesToPaneInbox(t *testing.T) {
	nc := startInProcessNATS(t)
	codecs := msg.DefaultCodecRegistry()
	pub := msg.NewNATSPublisher(nc, codecs)
	sub, err := nc.SubscribeSync(msg.T("pane", "p1", "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Minute)
	teamApprovalsHeld(pub)("p1", "r1", until, true)
	m, err := sub.NextMsg(time.Second)
	if err != nil {
		t.Fatal("nothing on pane.p1.inbox")
	}
	var env msg.NATSEnvelope
	if err := json.Unmarshal(m.Data, &env); err != nil {
		t.Fatal(err)
	}
	v, err := codecs.Decode(env.TypeTag, env.Payload)
	if err != nil {
		t.Fatalf("decode %s: %v", env.TypeTag, err)
	}
	h, ok := v.(*msg.MsgPaneTogetherHeld)
	if !ok || h.PaneID != "p1" || h.RequestID != "r1" || !h.On || h.Until != until.UnixMilli() {
		t.Fatalf("got %T %+v, want MsgPaneTogetherHeld p1 r1 on with the until", v, v)
	}
	var fields map[string]any
	_ = json.Unmarshal(env.Payload, &fields)
	for k := range fields {
		switch k {
		case "pane_id", "request_id", "until", "on":
		default:
			t.Errorf("payload carries %q", k)
		}
	}
}
