// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// SEC-REVIEW: merge.block_on names the security classes whose findings close
// the merge gate. Either file can add a class; neither can take one away.
func TestMergeBlockOnIsTheUnionOfBothFiles(t *testing.T) {
	orgPath := filepath.Join(t.TempDir(), "org.yaml")
	if err := os.WriteFile(orgPath, []byte("merge:\n  block_on: [secret]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proj := Load(mergeDir(t, "merge:\n  block_on: [risky_command, secret]\n"))
	r := Merge(LoadOrg(orgPath), proj).MergeRules()
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if !reflect.DeepEqual(r.BlockOn, []string{"risky_command", "secret"}) {
		t.Errorf("block_on = %v, want [risky_command secret]", r.BlockOn)
	}
	if r := Merge(LoadOrg(orgPath), Load(mergeDir(t, "merge:\n  block_on: []\n"))).MergeRules(); !reflect.DeepEqual(r.BlockOn, []string{"secret"}) {
		t.Errorf("an empty project list took the org class away: %v", r.BlockOn)
	}
	if r := Load(t.TempDir()).MergeRules(); len(r.BlockOn) != 0 {
		t.Errorf("no file blocks on %v", r.BlockOn)
	}
}

func TestMergeBlockOnRefusesAnUnknownClass(t *testing.T) {
	r := Load(mergeDir(t, "merge:\n  block_on: [secrets]\n")).MergeRules()
	if r.Err == nil {
		t.Fatalf("block_on [secrets] loaded: %+v", r)
	}
}
