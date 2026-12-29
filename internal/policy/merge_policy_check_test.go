// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"path/filepath"
	"testing"
)

// merge.require_policy_check binds from either file (it only adds to the
// floor), and is off when no file says it.
func TestRequirePolicyCheckFromEitherFile(t *testing.T) {
	if Load(mergeDir(t, "merge:\n  methods: [squash]\n")).MergeRules().RequirePolicyCheck {
		t.Fatal("off when no file says it")
	}
	if r := Load(mergeDir(t, "merge:\n  require_policy_check: true\n")).MergeRules(); r.Err != nil || !r.RequirePolicyCheck {
		t.Fatalf("project file true: %+v", r)
	}
	org := filepath.Join(t.TempDir(), "org.yaml")
	if err := os.WriteFile(org, []byte("merge:\n  require_policy_check: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proj := Load(mergeDir(t, "merge:\n  require_policy_check: false\n"))
	if r := Merge(LoadOrg(org), proj).MergeRules(); r.Err != nil || !r.RequirePolicyCheck {
		t.Fatalf("org true, project false: %+v (the project file cannot loosen it)", r)
	}
}
