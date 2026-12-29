// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// APPROVE-ROUTE (cli part): the humanoid reads the route on the request, and
// the escalation time is the request's arrival plus its escalate_after_sec.
func TestRequestApprovalRouteReadsTheRequest(t *testing.T) {
	before := time.Now()
	r, ok := requestApprovalRoute(&msg.MsgApprovalRequest{Route: &msg.ApprovalRoute{
		Owners: []string{"@org/api"}, Risk: msg.ApprovalRiskHigh, Backup: "leads", EscalateAfterSec: 900}})
	if !ok || len(r.Owners) != 1 || r.Owners[0] != "@org/api" || r.Risk != "high" || r.Backup != "leads" {
		t.Fatalf("route = %+v, %v", r, ok)
	}
	if d := r.EscalateAt.Sub(before); d < 15*time.Minute || d > 15*time.Minute+5*time.Second {
		t.Fatalf("EscalateAt is %v after the request, want 15m", d)
	}
	if _, ok := requestApprovalRoute(&msg.MsgApprovalRequest{}); ok {
		t.Fatal("a request with no route has one")
	}
	if r, ok := requestApprovalRoute(&msg.MsgApprovalRequest{Route: &msg.ApprovalRoute{Risk: "normal"}}); !ok || !r.EscalateAt.IsZero() {
		t.Fatalf("no wait: route = %+v, %v; want one that never escalates", r, ok)
	}
}

// A request that reaches the humanoid without a route gets the workspace's
// (CODEOWNERS + approval.route), and the notice names it.
func TestHumanoidFillsTheRouteFromTheWorkspace(t *testing.T) {
	h, ca, waits, _ := routedHumanoid(nil)
	h.approvalRouteOf = nil
	h.routeFor = func(r msg.MsgApprovalRequest) *msg.ApprovalRoute {
		return &msg.ApprovalRoute{Owners: []string{"@org/api"}, Risk: msg.ApprovalRiskNormal, Backup: "leads", EscalateAfterSec: 3600}
	}
	h.holdApproval(&msg.MsgApprovalRequest{RequestID: "req-f1", Description: "write: api/h.go"}, true)
	if len(ca.sent) != 1 || !strings.Contains(ca.sent[0].Content, "@org/api") {
		t.Fatalf("notice %+v lacks the owners", ca.sent)
	}
	if len(*waits) != 1 || (*waits)[0] <= 59*time.Minute {
		t.Fatalf("escalation wake-ups %v, want one at about 60m", *waits)
	}
}

var _ = channels.ApprovalRoute{}

// With no code owners and no backup group configured there is nobody to
// route to: the humanoid adds no route, so the notice stays as it was.
func TestHumanoidRouteNeedsOwnersOrBackup(t *testing.T) {
	var cfg config.Config
	cfg.WorkingDirectory = t.TempDir()
	cfg.RyshDir = t.TempDir()
	fill := humanoidRouteFor(cfg)
	r := fill(msg.MsgApprovalRequest{Type: msg.ApprovalTypeDestructive, Description: "rm -rf x"})
	if r != nil {
		t.Fatalf("route = %+v with nothing configured, want none", r)
	}
}
