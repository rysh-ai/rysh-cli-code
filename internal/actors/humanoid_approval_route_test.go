// SPDX-License-Identifier: Apache-2.0

package actors

// APPROVE-ROUTE (sprint 0.2.35, channels part): a held approval that carries a
// route says on the chat notice who it is routed to and when it goes to the
// backup; if it is still open at that time, one line in the same thread says
// it escalated. An answered approval gets no such line, and an approval
// without a route keeps today's notice.

import (
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func routedHumanoid(route *channels.ApprovalRoute) (*HumanoidActor, *captureAdapter, *[]time.Duration, *[]any) {
	ca := &captureAdapter{inbound: make(chan channels.InboundMessage)}
	in := &msg.MsgHumanoidInboundMessage{ChannelType: "telegram", SenderID: "42", ThreadID: "42"}
	var waits []time.Duration
	var later []any
	h := &HumanoidActor{
		name:        "assistant",
		adapters:    map[string]channels.ChannelAdapter{"telegram": ca},
		lastInbound: in,
		approvalRouteOf: func(*msg.MsgApprovalRequest) (channels.ApprovalRoute, bool) {
			if route == nil {
				return channels.ApprovalRoute{}, false
			}
			return *route, true
		},
		selfAfter: func(d time.Duration, m any) { waits = append(waits, d); later = append(later, m) },
	}
	return h, ca, &waits, &later
}

func TestApprovalNoticeNamesTheRoute(t *testing.T) {
	at := time.Now().Add(15 * time.Minute)
	h, ca, waits, _ := routedHumanoid(&channels.ApprovalRoute{Owners: []string{"@team-a"}, Risk: "high", Backup: "@leads", EscalateAt: at})
	h.holdApproval(&msg.MsgApprovalRequest{RequestID: "req-r1", Description: "write: deploy/prod.yaml"}, true)
	if len(ca.sent) != 1 {
		t.Fatalf("notice sends = %d, want 1", len(ca.sent))
	}
	for _, want := range []string{"Routed to the code owners: @team-a", "backup @leads", "Reply \"yes\""} {
		if !strings.Contains(ca.sent[0].Content, want) {
			t.Fatalf("notice %q lacks %q", ca.sent[0].Content, want)
		}
	}
	if len(*waits) != 1 || (*waits)[0] <= 14*time.Minute || (*waits)[0] > 15*time.Minute {
		t.Fatalf("escalation wake-ups %v, want one at about 15m", *waits)
	}
}

func TestApprovalNoticeWithoutRouteIsUnchanged(t *testing.T) {
	h, ca, waits, _ := routedHumanoid(nil)
	h.holdApproval(&msg.MsgApprovalRequest{RequestID: "req-r2", Description: "bash: ls"}, true)
	if len(ca.sent) != 1 || strings.Contains(ca.sent[0].Content, "Routed") {
		t.Fatalf("notice %+v: no route, so no route line", ca.sent)
	}
	if len(*waits) != 0 {
		t.Fatalf("escalation wake-ups %v without a route", *waits)
	}
}

func TestApprovalEscalationLineOnlyWhileOpen(t *testing.T) {
	route := &channels.ApprovalRoute{Owners: []string{"@team-a"}, Backup: "@leads", EscalateAt: time.Now().Add(time.Minute)}
	h, ca, _, later := routedHumanoid(route)
	h.holdApproval(&msg.MsgApprovalRequest{RequestID: "req-r3", Description: "bash: make deploy"}, true)
	h.holdApproval(&msg.MsgApprovalRequest{RequestID: "req-r4", Description: "bash: make clean"}, true)
	if len(*later) != 2 {
		t.Fatalf("escalation wake-ups %d, want 2", len(*later))
	}
	delete(h.pendingApprovals, "req-r4") // answered before its escalation time
	for _, m := range *later {
		h.handleApprovalEscalate(m)
	}
	if len(ca.sent) != 3 {
		t.Fatalf("sends = %d, want 2 notices + 1 escalation line (the answered one gets none)", len(ca.sent))
	}
	last := ca.sent[2]
	if !strings.Contains(last.Content, "Escalated to backup @leads") || last.ThreadID != "42" {
		t.Fatalf("escalation line %+v, want it in the notice's thread", last)
	}
	// A second wake-up for the same request sends nothing more.
	h.handleApprovalEscalate((*later)[0])
	if len(ca.sent) != 3 {
		t.Fatalf("sends = %d after a repeat wake-up, want 3", len(ca.sent))
	}
}
