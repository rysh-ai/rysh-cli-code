// SPDX-License-Identifier: Apache-2.0

package actors

// VOICE a, security-lead 15723 (c): a reply that came in by voice has no
// approval rights. A spoken "yes" on the call that is waiting on an approval
// decides nothing; the owner answers at the pane or in a typed channel.

import (
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func voiceDM(sender, thread, content string) *msg.MsgHumanoidInboundMessage {
	m := remoteDM(sender, thread, content)
	m.Metadata["voice"] = "true"
	m.Metadata["call_sid"] = thread
	return m
}

func TestVoiceReplyNeverDecidesAnApproval(t *testing.T) {
	h, _, drainResp := newAssistantForTest(t, "owner-1")
	no := false
	h.autoApprove = &no
	h.lastInbound = voiceDM("owner-1", "CA1", "deploy the fix")
	h.handleApprovalRequest(&msg.MsgApprovalRequest{RequestID: "req-v1", Description: "bash: make deploy"})
	if _, ok := h.pendingApprovals["req-v1"]; !ok {
		t.Fatal("voice-triggered tool call not held for approval")
	}
	for _, said := range []string{"yes", "approve", "yes always", "no"} {
		h.handleInboundMessage(voiceDM("owner-1", "CA1", said))
	}
	if got := drainResp(300 * time.Millisecond); len(got) != 0 {
		t.Fatalf("a spoken reply decided the approval (%d responses)", len(got))
	}
	if _, ok := h.pendingApprovals["req-v1"]; !ok {
		t.Fatal("a spoken reply cleared the held approval")
	}
}

// The voice refusal comes before the Teams card check in
// resolvePendingApproval: a card press that also says it came by voice decides
// nothing, even with a valid token on its own thread.
func TestVoiceRefusalComesBeforeTeamsCardPress(t *testing.T) {
	h := teamsApprovalHumanoid()
	press := teamsPress(tmTokB, "yes")
	if pa := h.resolvePendingApproval(press); pa == nil || pa.requestID != "req-b" {
		t.Fatalf("plain card press resolved %v, want req-b", pa)
	}
	press.Metadata["voice"] = "true"
	if pa := h.resolvePendingApproval(press); pa != nil {
		t.Fatalf("a card press marked voice resolved %s", pa.requestID)
	}
}
