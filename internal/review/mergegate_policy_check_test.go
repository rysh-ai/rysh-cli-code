// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func hasCode(g Gate, code string) bool {
	for _, r := range g.Reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}

// Under merge.require_policy_check a pull request that changes a policy
// file merges only when the rysh/policy check passed; a file list that could
// not be read is a reason too, since a policy change cannot be ruled out.
func TestGateRefusesAPolicyChangeWithoutThePolicyCheck(t *testing.T) {
	in := passingGate()
	in.Rules.RequirePolicyCheck = true
	in.PolicyFiles = []string{".rysh/policy.yaml"}
	if g := EvaluateGate(in); g.OK || !hasCode(g, "policy_unchecked") {
		t.Fatalf("policy change, no rysh/policy check: %+v", g)
	}
	in.Checks.List = append(in.Checks.List, Check{Name: PolicyCheckName, State: "failure"})
	if g := EvaluateGate(in); !hasCode(g, "policy_unchecked") {
		t.Fatalf("rysh/policy failed: %+v", g)
	}
	in.Checks.List[len(in.Checks.List)-1].State = "success"
	if g := EvaluateGate(in); hasCode(g, "policy_unchecked") {
		t.Fatalf("rysh/policy passed: %+v", g)
	}

	in = passingGate()
	in.Rules.RequirePolicyCheck = true
	in.FilesErr = errors.New("down")
	if g := EvaluateGate(in); g.OK || !hasCode(g, "policy_unchecked") {
		t.Fatalf("files unread: %+v", g)
	}

	in = passingGate()
	in.PolicyFiles = []string{".rysh/policy.yaml"}
	if g := EvaluateGate(in); !g.OK {
		t.Fatalf("rule off: a policy change alone does not close the gate: %+v", g)
	}
}

// Policy files are files named policy.yaml anywhere in the repository (the
// project file .rysh/policy.yaml, and an org policy repository's file).
func TestIsPolicyFile(t *testing.T) {
	for p, want := range map[string]bool{
		".rysh/policy.yaml": true, "policy.yaml": true, "org/teams/policy.yaml": true,
		"policy.yml": false, "docs/policy.md": false, "mypolicy.yaml": false, "": false,
	} {
		if IsPolicyFile(p) != want {
			t.Errorf("IsPolicyFile(%q) = %v, want %v", p, !want, want)
		}
	}
}

// PlanMerge reads the pull request's files when the rule is on and closes
// the gate on a policy change without the check.
func TestPlanMergeChecksAPolicyChange(t *testing.T) {
	ctx := context.Background()
	files := "GET " + repoPath + "/pulls/7/files"
	b, _ := json.Marshal([]map[string]string{{"filename": ".rysh/policy.yaml", "status": "modified", "patch": "@@ -1 +1 @@\n-a\n+b"}})

	f, in, _ := mergeFixture(t)
	f.set(files, 200, string(b))
	in.Rules.RequirePolicyCheck = true
	p, err := PlanMerge(ctx, in)
	if err != nil || p.Gate.OK || !hasCode(p.Gate, "policy_unchecked") || f.called(files) != 1 {
		t.Fatalf("gate %+v err %v files read %d, want closed by policy_unchecked after one read", p.Gate, err, f.called(files))
	}
	for _, r := range p.Gate.Reasons {
		if r.Code == "policy_unchecked" && !strings.Contains(r.Text, PolicyCheckName) {
			t.Fatalf("reason does not name the check: %q", r.Text)
		}
	}

	f2, in2, _ := mergeFixture(t)
	f2.set(files, 500, `{"message":"boom"}`)
	in2.Rules.RequirePolicyCheck = true
	if p, err := PlanMerge(ctx, in2); err != nil || p.Gate.OK || !hasCode(p.Gate, "policy_unchecked") {
		t.Fatalf("files read failing: gate %+v err %v", p.Gate, err)
	}
}
