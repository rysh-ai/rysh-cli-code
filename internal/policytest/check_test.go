// SPDX-License-Identifier: Apache-2.0

package policytest

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeCheckPolicy writes a policy file named name under dir and returns its path.
func writeCheckPolicy(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const denyRmBody = "bash:\n  deny: [\"rm -rf *\"]\n"

// A PR that drops a bash.deny rule makes the command it matched allowed:
// the check names that command as looser, from the rules alone.
func TestCheckFlagsNewlyAllowedCommand(t *testing.T) {
	dir := t.TempDir()
	o := CheckOptions{
		BasePath: writeCheckPolicy(t, dir, "base.yaml", denyRmBody),
		HeadPath: writeCheckPolicy(t, dir, "head.yaml", "bash:\n  deny: []\n"),
	}
	r, err := Check(o)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(r.Looser) != 1 || r.Looser[0].Command != "rm -rf x" || r.Looser[0].Now != Deny || r.Looser[0].Then != Allow {
		t.Fatalf("looser = %+v, want one row rm -rf x deny -> allow", r.Looser)
	}
	if len(r.Fail) != 0 {
		t.Fatalf("a project policy that loosens is reported, not failed: %v", r.Fail)
	}
	var out bytes.Buffer
	r.Format(&out, func(s string) string { return s }, 10)
	if !strings.Contains(out.String(), "looser") || !strings.Contains(out.String(), "rm -rf x") {
		t.Fatalf("report does not show the newly allowed command:\n%s", out.String())
	}
}

// A head file that does not parse fails the check, as it would fail closed
// at load.
func TestCheckUnparseableHeadFails(t *testing.T) {
	dir := t.TempDir()
	_, err := Check(CheckOptions{
		BasePath: writeCheckPolicy(t, dir, "base.yaml", denyRmBody),
		HeadPath: writeCheckPolicy(t, dir, "head.yaml", "bash: [\n"),
	})
	if err == nil {
		t.Fatal("an unparseable head policy passed the check")
	}
}

// On the org policy, any change that loosens a verdict fails the check; one
// that only tightens passes.
func TestCheckOrgDenyLoosenedFails(t *testing.T) {
	dir := t.TempDir()
	base := writeCheckPolicy(t, dir, "base.yaml", denyRmBody)
	loose := writeCheckPolicy(t, dir, "loose.yaml", "bash:\n  deny: []\n")
	r, err := Check(CheckOptions{BasePath: base, HeadPath: loose, Org: true})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(r.Fail) == 0 || !strings.Contains(strings.Join(r.Fail, "\n"), "rm -rf x") {
		t.Fatalf("org deny loosened but the check did not fail on it: %v", r.Fail)
	}
	tight := writeCheckPolicy(t, dir, "tight.yaml", "bash:\n  deny: [\"rm -rf *\", \"curl *\"]\n")
	r, err = Check(CheckOptions{BasePath: base, HeadPath: tight, Org: true})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(r.Fail) != 0 || len(r.Tighter) != 1 || r.Tighter[0].Command != "curl x" {
		t.Fatalf("tightening org change: fail %v tighter %+v, want pass and one row curl x", r.Fail, r.Tighter)
	}
}

// A PR that adds the policy file has no base: every rule in it is new. An
// always_gate rule names a tool (bash), so it asks for any command.
func TestCheckMissingBaseIsANewFile(t *testing.T) {
	dir := t.TempDir()
	r, err := Check(CheckOptions{
		BasePath: filepath.Join(dir, "absent.yaml"),
		HeadPath: writeCheckPolicy(t, dir, "head.yaml", "approval:\n  always_gate: [\"bash\"]\n"),
	})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(r.Tighter) != 1 || r.Tighter[0].Then != Ask {
		t.Fatalf("tighter = %+v, want one ask row for the new gate", r.Tighter)
	}
}

// Calls handed in (claude's transcripts) are replayed with the rule probes.
func TestCheckReplaysGivenCalls(t *testing.T) {
	dir := t.TempDir()
	r, err := Check(CheckOptions{
		BasePath: writeCheckPolicy(t, dir, "base.yaml", denyRmBody),
		HeadPath: writeCheckPolicy(t, dir, "head.yaml", "bash:\n  deny: []\n"),
		Calls:    []Call{{At: now, Agent: "claude", Tool: "Bash", Command: "rm -rf build"}},
	})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	found := false
	for _, row := range r.Looser {
		if row.Command == "rm -rf build" && row.Agent == "claude" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the given call was not replayed: %+v", r.Looser)
	}
}
