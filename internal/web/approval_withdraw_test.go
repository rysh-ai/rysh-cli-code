// SPDX-License-Identifier: Apache-2.0

package web

import (
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// C6 (sprint 0.2.18, cli-core condition 3): an approval answered elsewhere (here: withdrawn by an interrupt, which
// the pane publishes as a refusal under the request's id) closes for every web client, and a late answer to that
// id is refused visibly instead of reaching the orchestrator.
func TestAWithdrawnApprovalIsResolvedForEveryClientAndALateAnswerIsRefused(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	conn := dialWS(t, port, "")
	time.Sleep(200 * time.Millisecond) // the hub registers the client before the event
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	if err := pub.Send(msg.T("pane", "pane-1", "approval", "response"),
		&msg.MsgApprovalResponse{RequestID: "req-w", Decision: msg.DecisionNo, Reason: "withdrawn: interrupted"}); err != nil {
		t.Fatal(err)
	}
	data := readWSType(t, conn, "approval_resolved", 5*time.Second)
	if data["request_id"] != "req-w" || data["pane_id"] != "pane-1" || !strings.Contains(data["reason"].(string), "withdrawn") {
		t.Fatalf("approval_resolved = %v, want req-w on pane-1, withdrawn", data)
	}

	sub, err := nc.SubscribeSync(msg.T("pane", "pane-1", "approval", "response"))
	if err != nil {
		t.Fatal(err)
	}
	_ = nc.Flush()
	sendWSCommand(t, conn, "approval_response", map[string]any{"pane_id": "pane-1", "request_id": "req-w", "decision": "yes"})
	e := readWSType(t, conn, "approval_error", 5*time.Second)
	if s, _ := e["error"].(string); !strings.Contains(s, "no longer open") {
		t.Errorf("approval_error = %q, want it to say the request is no longer open", s)
	}
	if m, err := sub.NextMsg(300 * time.Millisecond); err == nil {
		t.Fatalf("a late answer to a withdrawn request still published: %s", m.Data)
	}
}
