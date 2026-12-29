// SPDX-License-Identifier: Apache-2.0

package approvalroute

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/codeowners"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

var owners = codeowners.Parse([]byte("/api/ @org/api\n/web/ @web-lead\n"))

func diffReq(path, desc string) *msg.MsgApprovalRequest {
	return &msg.MsgApprovalRequest{RequestID: "r", Type: msg.ApprovalTypeDiff, Description: desc,
		Diff: &msg.DiffPayload{FilePath: path}}
}

// A write to an owned path goes to its owners first, with the policy's
// backup group and the normal wait.
func TestDiffRouteNamesOwnersAndBackup(t *testing.T) {
	root := t.TempDir()
	r := For(diffReq(filepath.Join(root, "api", "h.go"), "Apply changes to api/h.go?"), root, owners,
		policy.ApprovalRoute{Backup: "leads"})
	want := &msg.ApprovalRoute{Owners: []string{"@org/api"}, Risk: msg.ApprovalRiskNormal, Backup: "leads",
		EscalateAfterSec: int(policy.DefaultRouteNormalAfter / time.Second)}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("route = %+v, want %+v", r, want)
	}
}

// A request a policy rule gated, or a destructive command, is high risk and
// carries the short wait.
func TestHighRiskRouteCarriesShortTimeout(t *testing.T) {
	root := t.TempDir()
	pol := policy.ApprovalRoute{HighAfter: 5 * time.Minute}
	gated := For(diffReq("api/h.go", "Apply changes to api/h.go? [gated by policy rule approval.always_gate[0]]"), root, owners, pol)
	if gated.Risk != msg.ApprovalRiskHigh || gated.EscalateAfterSec != 300 {
		t.Fatalf("gated route = %+v, want high, 300 s", gated)
	}
	cmd := For(&msg.MsgApprovalRequest{Type: msg.ApprovalTypeDestructive, Description: "Execute potentially destructive command: rm -rf x"}, root, owners, pol)
	if cmd.Risk != msg.ApprovalRiskHigh || cmd.EscalateAfterSec != 300 {
		t.Fatalf("destructive route = %+v, want high, 300 s", cmd)
	}
}

// No owner for the path, no CODEOWNERS file, or a call with no path (a shell
// command): the route names no owners, so the request goes to the team.
func TestUnmappedOwnerFallsBackToTeam(t *testing.T) {
	root := t.TempDir()
	for name, r := range map[string]*msg.ApprovalRoute{
		"unowned path": For(diffReq("docs/a.md", "Apply"), root, owners, policy.ApprovalRoute{}),
		"no file":      For(diffReq("api/h.go", "Apply"), root, nil, policy.ApprovalRoute{}),
		"shell":        For(&msg.MsgApprovalRequest{Type: msg.ApprovalTypeDestructive, Description: "x"}, root, owners, policy.ApprovalRoute{}),
	} {
		if r == nil || len(r.Owners) != 0 {
			t.Errorf("%s: route = %+v, want one with no owners", name, r)
		}
	}
}

// A path outside the repository (absolute elsewhere, or climbing out) has
// no owners in it.
func TestPathOutsideRepoHasNoOwners(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"/etc/api/h.go", "../api/h.go", filepath.Join(filepath.Dir(root), "api", "h.go")} {
		if r := For(diffReq(p, "Apply"), root, owners, policy.ApprovalRoute{}); len(r.Owners) != 0 {
			t.Errorf("For(%q) owners = %v, want none", p, r.Owners)
		}
	}
}

// Requests that are not approve/deny decisions (questions, choices) get no
// route: they never leave the pane.
func TestQuestionsHaveNoRoute(t *testing.T) {
	for _, typ := range []msg.ApprovalType{msg.ApprovalTypeQuestion, msg.ApprovalTypeChoice} {
		if r := For(&msg.MsgApprovalRequest{Type: typ}, t.TempDir(), owners, policy.ApprovalRoute{}); r != nil {
			t.Errorf("%s: route = %+v, want nil", typ, r)
		}
	}
}
