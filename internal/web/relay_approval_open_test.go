// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CHROME b A2-cli (T2 ledger 1872 RW2-3, security-lead-rysh-code 16131): a relayed approval_response is answered
// only when its request id is an approval this host forwarded for THAT pane and that is still open. Anything else
// (never asked, asked on another pane, already answered or withdrawn) answers 409 and publishes nothing.

// listenApprovals runs the hub and the approval subscriptions as Start does.
func (h *relayHarness) listenApprovals(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.s.hub = newHub()
	go h.s.hub.run(ctx)
	h.s.subscribeApprovalRequests()
	h.s.subscribeApprovalResponses()
}

// askApproval publishes a pane's approval request as the orchestrator does and waits until the host has it.
func (h *relayHarness) askApproval(t *testing.T, paneID, requestID string) {
	t.Helper()
	pub := msg.NewNATSPublisher(h.nc, msg.DefaultCodecRegistry())
	if err := pub.Send(msg.T("pane", paneID, "approval", "request"),
		&msg.MsgApprovalRequest{RequestID: requestID, Type: msg.ApprovalTypeDestructive, Description: "rm -rf build/"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.s.approvalTypesMu.Lock()
		_, ok := h.s.approvalTypes[requestID]
		h.s.approvalTypesMu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the host never saw request %s", requestID)
}

func TestRelayApprovalNeedsOpenRequestOfPane(t *testing.T) {
	h := newRelayHarness(t)
	h.listenApprovals(t)
	owner := RelayCaller{Sender: "user-1", Registrant: "user-1", ShareID: "share-1"}
	responses, err := h.nc.SubscribeSync(msg.T("pane", "*", "approval", "response"))
	if err != nil {
		t.Fatal(err)
	}
	answer := func(id, pane, req string) RelayResponse {
		return h.serve(t, owner, RelayRequest{ID: id, Kind: "ws", Action: "approval_response",
			Data: markedData(map[string]any{"pane_id": pane, "request_id": req, "decision": "yes"})})
	}
	noPublish := func(what string) {
		t.Helper()
		if m, err := responses.NextMsg(200 * time.Millisecond); err == nil {
			t.Errorf("%s published an answer: %s", what, m.Data)
		}
	}

	if got := answer("a1", "p1", "never-asked"); got.Status != http.StatusConflict {
		t.Errorf("an answer to a request never asked = %d %q, want 409", got.Status, got.Error)
	}
	noPublish("an answer to a request never asked")

	h.askApproval(t, "p1", "req-open")
	if got := answer("a2", "p2", "req-open"); got.Status != http.StatusConflict {
		t.Errorf("an answer naming another pane = %d %q, want 409", got.Status, got.Error)
	}
	noPublish("an answer naming another pane")

	if got := answer("a3", "p1", "req-open"); got.Status != http.StatusOK {
		t.Fatalf("an answer to the open request of its pane = %d %q, want 200", got.Status, got.Error)
	}
	m, err := responses.NextMsg(2 * time.Second)
	if err != nil || m.Subject != msg.T("pane", "p1", "approval", "response") {
		t.Fatalf("the answer was not published on p1 (%v)", err)
	}
	// Answered: a second answer is refused.
	deadline := time.Now().Add(2 * time.Second)
	for !h.s.approvalResolved("req-open") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := answer("a4", "p1", "req-open"); got.Status != http.StatusConflict {
		t.Errorf("a second answer = %d %q, want 409", got.Status, got.Error)
	}
	noPublish("a second answer")
}
