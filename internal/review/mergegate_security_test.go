// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func secFinding(class string) *SecScan {
	return &SecScan{Files: 1, Findings: []SecFinding{{Class: class, Path: "a", Line: 1, Rule: "r", Text: "t"}}}
}

func TestGateBlocksOnSecurityFindingsTheBlockOnNames(t *testing.T) {
	cases := []struct {
		name    string
		blockOn []string
		scan    *SecScan
		err     error
		want    string // "" = gate open
	}{
		{"secret blocked", []string{"secret"}, secFinding(SecSecret), nil, "security_secret"},
		{"risky blocked", []string{"risky_command", "secret"}, secFinding(SecRiskyCommand), nil, "security_risky_command"},
		{"class not named", []string{"secret"}, secFinding(SecDependency), nil, ""},
		{"clean scan", []string{"secret", "dependency"}, &SecScan{Files: 3}, nil, ""},
		{"no scan", []string{"secret"}, nil, nil, "security_unknown"},
		{"diff unreadable", []string{"secret"}, nil, errors.New("boom"), "security_unknown"},
		{"capped scan", []string{"dependency"}, &SecScan{Files: 9, Capped: true}, nil, "security_unknown"},
		{"no block_on, no scan", nil, nil, nil, ""},
	}
	for _, c := range cases {
		in := passingGate()
		in.Rules.BlockOn, in.Security, in.SecurityErr = c.blockOn, c.scan, c.err
		g := EvaluateGate(in)
		got := strings.Join(codes(g), ",")
		if got != c.want || g.OK != (c.want == "") {
			t.Errorf("%s: gate ok=%v reasons %q, want %q", c.name, g.OK, got, c.want)
		}
	}
}

func filesBody(t *testing.T, path, patch string) string {
	t.Helper()
	b, err := json.Marshal([]map[string]string{{"filename": path, "status": "modified", "patch": patch}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPlanMergeScansTheDiffOnlyWhenThePolicyBlocks(t *testing.T) {
	ctx := context.Background()
	files := "GET " + repoPath + "/pulls/7/files"

	f, in, _ := mergeFixture(t)
	f.set(files, 200, filesBody(t, "a.env", patch("+T="+fakeKey())))
	p, err := PlanMerge(ctx, in)
	if err != nil || !p.Gate.OK || f.called(files) != 0 {
		t.Fatalf("no block_on: gate %+v err %v, files read %d times (want open, unread)", p.Gate, err, f.called(files))
	}

	in.Rules.BlockOn = []string{"secret"}
	p, err = PlanMerge(ctx, in)
	if err != nil || p.Gate.OK || !strings.Contains(strings.Join(codes(p.Gate), ","), "security_secret") || f.called(files) != 1 {
		t.Fatalf("block_on secret: gate %+v err %v files read %d, want closed by security_secret after one read", p.Gate, err, f.called(files))
	}
	for _, r := range p.Gate.Reasons {
		if strings.Contains(r.Text, fakeKey()) {
			t.Fatalf("a reason repeats the secret: %q", r.Text)
		}
	}

	f2, in2, _ := mergeFixture(t)
	f2.set(files, 500, `{"message":"boom"}`)
	in2.Rules.BlockOn = []string{"dependency"}
	if p, err := PlanMerge(ctx, in2); err != nil || p.Gate.OK || !strings.Contains(strings.Join(codes(p.Gate), ","), "security_unknown") {
		t.Fatalf("unreadable diff: gate %+v err %v, want closed by security_unknown", p.Gate, err)
	}
}
