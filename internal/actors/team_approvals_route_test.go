// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// The daemon's Route hook reads CODEOWNERS and approval.route as they are on
// disk at the request, off the mailbox (APPROVE-ROUTE, sprint 0.2.35).
func TestTeamApprovalsRouteReadsCodeownersAndPolicy(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "CODEOWNERS"), []byte("/api/ @org/api\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pol := &policy.Policy{Route: policy.ApprovalRoute{Backup: "leads"}}
	hook := teamApprovalsRouteFor(root, func() *policy.Policy { return pol })
	r := hook("p1", msg.MsgApprovalRequest{RequestID: "r", Type: msg.ApprovalTypeDiff,
		Diff: &msg.DiffPayload{FilePath: filepath.Join(root, "api", "h.go")}})
	if r == nil || len(r.Owners) != 1 || r.Owners[0] != "@org/api" || r.Backup != "leads" || r.Risk != msg.ApprovalRiskNormal {
		t.Fatalf("route = %+v", r)
	}
	// A later edit to approval.route is read at the next request.
	pol = &policy.Policy{Route: policy.ApprovalRoute{Backup: "night-shift"}}
	if r := hook("p1", msg.MsgApprovalRequest{RequestID: "r2", Type: msg.ApprovalTypeDestructive}); r == nil || r.Backup != "night-shift" || len(r.Owners) != 0 {
		t.Fatalf("route after the edit = %+v", r)
	}
}

// No repository root (not a git checkout): the request goes to the team,
// with the policy's backup and wait.
func TestTeamApprovalsRouteWithoutRepo(t *testing.T) {
	hook := teamApprovalsRouteFor("", func() *policy.Policy { return policy.Empty() })
	r := hook("p1", msg.MsgApprovalRequest{RequestID: "r", Type: msg.ApprovalTypeDiff, Diff: &msg.DiffPayload{FilePath: "/x/api/h.go"}})
	if r == nil || len(r.Owners) != 0 || r.EscalateAfterSec != int(policy.DefaultRouteNormalAfter.Seconds()) {
		t.Fatalf("route = %+v", r)
	}
}
