// SPDX-License-Identifier: Apache-2.0

package review

import (
	"errors"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// passingGate is an input whose gate is open: every later test breaks one
// thing and expects exactly that reason.
func passingGate() GateInput {
	return GateInput{
		PR:        PRInfo{Number: 7, State: "open", Base: "main", HeadSHA: headSHA, Mergeable: "clean", BehindKnown: true},
		Checks:    Checks{List: []Check{{Name: "test", State: "success"}}, Summary: ChecksSummary{Total: 1, Pass: 1}},
		Rules:     policy.MergeRules{Methods: []string{"merge", "rebase", "squash"}, Source: "none"},
		Method:    "squash",
		LocalHead: headSHA,
	}
}

func codes(g Gate) []string {
	var out []string
	for _, r := range g.Reasons {
		out = append(out, r.Code)
	}
	return out
}

func TestGateOpensOnlyWhenEverythingPasses(t *testing.T) {
	if g := EvaluateGate(passingGate()); !g.OK || len(g.Reasons) != 0 {
		t.Fatalf("gate = %+v", g)
	}
}

func TestGateReasons(t *testing.T) {
	boom := errors.New("read failed")
	cases := []struct {
		name string
		edit func(*GateInput)
		want string
	}{
		{"failing check", func(in *GateInput) { in.Checks.Summary.Fail, in.Checks.Summary.Total = 1, 2 }, "checks_failing"},
		{"pending check", func(in *GateInput) { in.Checks.Summary.Pending, in.Checks.Summary.Total = 1, 2 }, "checks_pending"},
		{"checks read failed", func(in *GateInput) { in.ChecksErr = boom }, "checks_unknown"},
		{"no checks at all", func(in *GateInput) { in.Checks = Checks{} }, "checks_unknown"},
		{"checks capped", func(in *GateInput) { in.Checks.Capped = true }, "checks_unknown"},
		{"required check missing", func(in *GateInput) { in.Rules.RequireChecks = []string{"lint"} }, "checks_unknown"},
		{"required check failed", func(in *GateInput) {
			in.Rules.RequireChecks = []string{"test"}
			in.Checks.List[0].State = "skipped"
		}, "checks_unknown"},
		{"open todo", func(in *GateInput) { in.TodosOpen = []string{"c1"} }, "todos_open"},
		{"todos unreadable", func(in *GateInput) { in.TodosErr = boom }, "todos_open"},
		{"conflict", func(in *GateInput) { in.PR.Mergeable = "conflict" }, "conflict"},
		{"github blocked", func(in *GateInput) { in.PR.Mergeable = "blocked" }, "github_blocked"},
		{"github unknown", func(in *GateInput) { in.PR.Mergeable = "unknown" }, "github_blocked"},
		{"mergeable unread", func(in *GateInput) { in.PR.Mergeable = "" }, "github_blocked"},
		{"draft", func(in *GateInput) { in.PR.Draft = true }, "draft"},
		{"closed", func(in *GateInput) { in.PR.State = "closed" }, "pr_closed"},
		{"merged", func(in *GateInput) { in.PR.State = "merged" }, "pr_closed"},
		{"pr unread", func(in *GateInput) { in.PR.State = "" }, "pr_closed"},
		{"head moved", func(in *GateInput) { in.LocalHead = baseSHA }, "head_moved"},
		{"local head unread", func(in *GateInput) { in.LocalHeadErr = boom }, "head_moved"},
		{"local head empty", func(in *GateInput) { in.LocalHead = "" }, "head_moved"},
		{"policy deny", func(in *GateInput) { in.Rules.Deny = true }, "policy_denied"},
		{"method not allowed", func(in *GateInput) { in.Rules.Methods = []string{"merge"} }, "policy_denied"},
		{"no method allowed", func(in *GateInput) { in.Rules.Methods = []string{} }, "policy_denied"},
		{"policy unreadable", func(in *GateInput) { in.Rules = policy.MergeRules{Err: boom} }, "policy_unreadable"},
		{"behind with up-to-date", func(in *GateInput) { in.Rules.RequireUpToDate, in.PR.BehindBy = true, 2 }, "behind_base"},
		{"behind unread with up-to-date", func(in *GateInput) { in.Rules.RequireUpToDate, in.PR.BehindKnown = true, false }, "behind_base"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := passingGate()
			c.edit(&in)
			g := EvaluateGate(in)
			if g.OK {
				t.Fatalf("gate open: %+v", g)
			}
			found := false
			for _, code := range codes(g) {
				if code == c.want {
					found = true
				}
			}
			if !found {
				t.Fatalf("reasons %v, want %s", codes(g), c.want)
			}
		})
	}
}

func TestGateBehindWithoutUpToDateIsNotAReason(t *testing.T) {
	in := passingGate()
	in.PR.BehindBy, in.PR.BehindKnown = 5, true
	if g := EvaluateGate(in); !g.OK {
		t.Fatalf("gate = %+v", g)
	}
}

func TestGateAllowNoChecksOnlyForZeroChecks(t *testing.T) {
	in := passingGate()
	in.Checks = Checks{}
	in.Rules.AllowNoChecks = true
	if g := EvaluateGate(in); !g.OK {
		t.Fatalf("allow_no_checks with zero checks: %+v", g)
	}
	// It never loosens a failing, pending or unreadable check.
	for _, edit := range []func(*GateInput){
		func(in *GateInput) { in.Checks.Summary = ChecksSummary{Total: 1, Fail: 1} },
		func(in *GateInput) { in.Checks.Summary = ChecksSummary{Total: 1, Pending: 1} },
		func(in *GateInput) { in.ChecksErr = errors.New("x") },
	} {
		in := passingGate()
		in.Rules.AllowNoChecks = true
		edit(&in)
		if g := EvaluateGate(in); g.OK {
			t.Fatalf("allow_no_checks loosened %+v", g)
		}
	}
	// An unreadable policy gives no allowance either.
	in = passingGate()
	in.Checks = Checks{}
	in.Rules = policy.MergeRules{AllowNoChecks: true, Methods: []string{"squash"}, Err: errors.New("x")}
	if g := EvaluateGate(in); g.OK {
		t.Fatal("an unreadable policy opened the gate")
	}
}

func TestGateZeroValueIsClosed(t *testing.T) {
	if g := EvaluateGate(GateInput{}); g.OK {
		t.Fatal("an empty input opened the gate")
	}
}

func TestMergeTokenBindsWhatTheReviewerSaw(t *testing.T) {
	g := EvaluateGate(passingGate())
	base := mergeToken("acme/widgets", 7, headSHA, "squash", g, "h1", nil)
	for name, other := range map[string]string{
		"repo":   mergeToken("acme/other", 7, headSHA, "squash", g, "h1", nil),
		"pr":     mergeToken("acme/widgets", 8, headSHA, "squash", g, "h1", nil),
		"head":   mergeToken("acme/widgets", 7, baseSHA, "squash", g, "h1", nil),
		"method": mergeToken("acme/widgets", 7, headSHA, "merge", g, "h1", nil),
		"gate":   mergeToken("acme/widgets", 7, headSHA, "squash", Gate{Reasons: []Reason{{Code: "draft"}}}, "h1", nil),
		"policy": mergeToken("acme/widgets", 7, headSHA, "squash", g, "h2", nil),
		"todos":  mergeToken("acme/widgets", 7, headSHA, "squash", g, "h1", []string{"c1"}),
	} {
		if other == base {
			t.Errorf("token ignores %s", name)
		}
	}
	if mergeToken("acme/widgets", 7, headSHA, "squash", g, "h1", []string{"b", "a"}) != mergeToken("acme/widgets", 7, headSHA, "squash", g, "h1", []string{"a", "b"}) {
		t.Error("todo order changed the token")
	}
}
