// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePolicyFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// rysh policy check --org fails on an org policy change that loosens a deny,
// prints the command it would now allow, and passes a project policy change
// that only reports it.
func TestPolicyCheckCmdFailsOnLoosenedOrgDeny(t *testing.T) {
	dir := t.TempDir()
	base := writePolicyFile(t, dir, "base.yaml", "bash:\n  deny: [\"rm -rf *\"]\n")
	head := writePolicyFile(t, dir, "head.yaml", "bash:\n  deny: []\n")

	var out bytes.Buffer
	err := runPolicy([]string{"check", "--org", "--base", base, head}, &out)
	if err == nil {
		t.Fatalf("org deny loosened but rysh policy check passed:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "rm -rf x") {
		t.Fatalf("output does not name the newly allowed command:\n%s", out.String())
	}

	out.Reset()
	if err := runPolicy([]string{"check", "--base", base, head}, &out); err != nil {
		t.Fatalf("project policy loosening should be reported, not failed: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "looser") {
		t.Fatalf("project report does not show the looser change:\n%s", out.String())
	}
}

// A head file that does not parse fails the check.
func TestPolicyCheckCmdUnparseableHeadFails(t *testing.T) {
	dir := t.TempDir()
	head := writePolicyFile(t, dir, "head.yaml", "bash: [\n")
	if err := runPolicy([]string{"check", head}, &bytes.Buffer{}); err == nil {
		t.Fatal("an unparseable policy passed rysh policy check")
	}
}

// Bad usage is an error, never a pass.
func TestPolicyCheckCmdUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"check"}, {"nope"}, {"check", "--base"}} {
		if err := runPolicy(args, &bytes.Buffer{}); err == nil {
			t.Fatalf("runPolicy(%q) passed", args)
		}
	}
}
