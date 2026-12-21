// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func mergeDir(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestMergeRulesDefaultsWithoutAFile(t *testing.T) {
	r := Load(t.TempDir()).MergeRules()
	if r.Err != nil || r.Deny || r.AllowNoChecks || r.RequireUpToDate || len(r.RequireChecks) != 0 {
		t.Fatalf("defaults = %+v", r)
	}
	if !reflect.DeepEqual(r.Methods, []string{"merge", "rebase", "squash"}) {
		t.Fatalf("methods = %v", r.Methods)
	}
	if r.Source != "none" || r.Hash != "" {
		t.Fatalf("source %q hash %q", r.Source, r.Hash)
	}
}

func TestMergeRulesFromTheProjectFile(t *testing.T) {
	p := Load(mergeDir(t, "merge:\n  methods: [squash]\n  require_checks: [test, lint]\n  allow_no_checks: true\n  require_up_to_date: true\n"))
	r := p.MergeRules()
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if !reflect.DeepEqual(r.Methods, []string{"squash"}) || !reflect.DeepEqual(r.RequireChecks, []string{"lint", "test"}) || !r.RequireUpToDate {
		t.Fatalf("rules = %+v", r)
	}
	// G3-3 (security-lead ledger 438): the project file is agent-writable, so
	// its allow_no_checks: true does not count.
	if r.AllowNoChecks {
		t.Fatal("allow_no_checks from the project file must not loosen the floor")
	}
	if r.Source != "project" || len(r.Hash) != 64 {
		t.Fatalf("source %q hash len %d", r.Source, len(r.Hash))
	}
}

func TestMergeSectionFailsClosedOnUnknownKeysAndBadMethods(t *testing.T) {
	for _, body := range []string{
		"merge:\n  allow_failing_checks: true\n",
		"merge:\n  methods: [fastforward]\n",
		"merge: yes\n",
	} {
		p := Load(mergeDir(t, body))
		if p.Err == nil {
			t.Errorf("%q parsed", body)
		}
		if r := p.MergeRules(); r.Err == nil {
			t.Errorf("%q: MergeRules has no Err", body)
		}
	}
}

func TestMergeRulesStrictestWinsWithTheOrgFile(t *testing.T) {
	orgDir := t.TempDir()
	orgPath := filepath.Join(orgDir, "org.yaml")
	if err := os.WriteFile(orgPath, []byte("merge:\n  methods: [squash, merge]\n  require_checks: [build]\n  allow_no_checks: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proj := Load(mergeDir(t, "merge:\n  methods: [merge, rebase]\n  require_checks: [test]\n  allow_no_checks: true\n  require_up_to_date: true\n"))
	r := Merge(LoadOrg(orgPath), proj).MergeRules()
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if !reflect.DeepEqual(r.Methods, []string{"merge"}) {
		t.Errorf("methods = %v, want the intersection [merge]", r.Methods)
	}
	if !reflect.DeepEqual(r.RequireChecks, []string{"build", "test"}) {
		t.Errorf("require_checks = %v, want the union", r.RequireChecks)
	}
	if r.AllowNoChecks {
		t.Error("the org said allow_no_checks: false; the project cannot loosen it")
	}
	if !r.RequireUpToDate {
		t.Error("require_up_to_date from either file binds")
	}
	if r.Source != "org+project" || !strings.Contains(r.Hash, "+") {
		t.Errorf("source %q hash %q", r.Source, r.Hash)
	}

	// deny from the org binds whatever the project says.
	if err := os.WriteFile(orgPath, []byte("merge:\n  deny: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := Merge(LoadOrg(orgPath), proj).MergeRules(); !r.Deny {
		t.Error("org deny did not bind")
	}
	// Disjoint methods leave none: every method is refused.
	if err := os.WriteFile(orgPath, []byte("merge:\n  methods: [squash]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := Merge(LoadOrg(orgPath), proj).MergeRules(); len(r.Methods) != 0 {
		t.Errorf("methods = %v, want none", r.Methods)
	}
}

func TestAllowNoChecksOnlyFromTheOrgFile(t *testing.T) {
	orgPath := filepath.Join(t.TempDir(), "org.yaml")
	if err := os.WriteFile(orgPath, []byte("merge:\n  allow_no_checks: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := Merge(LoadOrg(orgPath), Load(t.TempDir())).MergeRules(); !r.AllowNoChecks {
		t.Error("org allow_no_checks: true with no project file must count")
	}
	if r := Merge(LoadOrg(orgPath), Load(mergeDir(t, "merge:\n  allow_no_checks: false\n"))).MergeRules(); r.AllowNoChecks {
		t.Error("a project false must still win")
	}
	if r := Merge(LoadOrg(orgPath), Load(mergeDir(t, "merge:\n  methods: [squash]\n"))).MergeRules(); !r.AllowNoChecks {
		t.Error("a project file that does not mention it leaves the org's true")
	}
}

func TestMergeRulesFailClosedOnAMissingOrgFile(t *testing.T) {
	r := Merge(LoadOrg(filepath.Join(t.TempDir(), "gone.yaml")), Load(t.TempDir())).MergeRules()
	if r.Err == nil {
		t.Fatal("a configured, missing org file must fail the merge rules")
	}
}

// CI-LOOP (sprint 0.2.26): merge.ci_autofix sends a failed check's log to the
// agent without a click. It counts only from the org file (the project file
// is agent-writable, as for allow_no_checks); ci_max_tries is 1..10 and the
// lowest set value wins; 0 means the review package's default.
func TestCIAutofixOnlyFromTheOrgFile(t *testing.T) {
	if r := Load(mergeDir(t, "merge:\n  ci_autofix: true\n")).MergeRules(); r.Err != nil || r.CIAutofix {
		t.Errorf("project ci_autofix: true gave %v (err %v); a project file must not turn it on", r.CIAutofix, r.Err)
	}
	orgPath := filepath.Join(t.TempDir(), "org.yaml")
	if err := os.WriteFile(orgPath, []byte("merge:\n  ci_autofix: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := Merge(LoadOrg(orgPath), Load(t.TempDir())).MergeRules(); !r.CIAutofix {
		t.Error("org ci_autofix: true with no project file must count")
	}
	if r := Merge(LoadOrg(orgPath), Load(mergeDir(t, "merge:\n  ci_autofix: false\n"))).MergeRules(); r.CIAutofix {
		t.Error("a project false must win over the org true")
	}
	if r := Merge(LoadOrg(orgPath), Load(mergeDir(t, "merge:\n  methods: [squash]\n"))).MergeRules(); !r.CIAutofix {
		t.Error("a project file that does not mention it leaves the org's true")
	}
	if r := Load(t.TempDir()).MergeRules(); r.CIAutofix || r.CIMaxTries != 0 {
		t.Errorf("no file: ci_autofix %v, ci_max_tries %d; want off, 0", r.CIAutofix, r.CIMaxTries)
	}
}

func TestCIMaxTriesLowestWinsAndIsBounded(t *testing.T) {
	if r := Load(mergeDir(t, "merge:\n  ci_max_tries: 2\n")).MergeRules(); r.Err != nil || r.CIMaxTries != 2 {
		t.Errorf("project ci_max_tries 2 gave %d (err %v)", r.CIMaxTries, r.Err)
	}
	for _, c := range []struct{ org, project, want int }{{5, 2, 2}, {2, 5, 2}, {4, 0, 4}} {
		orgPath := filepath.Join(t.TempDir(), "org.yaml")
		if err := os.WriteFile(orgPath, []byte("merge:\n  ci_max_tries: "+strconv.Itoa(c.org)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		proj := t.TempDir()
		if c.project != 0 {
			proj = mergeDir(t, "merge:\n  ci_max_tries: "+strconv.Itoa(c.project)+"\n")
		}
		if r := Merge(LoadOrg(orgPath), Load(proj)).MergeRules(); r.CIMaxTries != c.want {
			t.Errorf("org %d project %d: ci_max_tries %d, want %d", c.org, c.project, r.CIMaxTries, c.want)
		}
	}
	for _, doc := range []string{"merge:\n  ci_max_tries: 0\n", "merge:\n  ci_max_tries: 11\n", "merge:\n  ci_max_tries: -1\n", "merge:\n  ci_autofix: maybe\n"} {
		if p := Load(mergeDir(t, doc)); p.Err == nil {
			t.Errorf("%q loaded; want a policy error (fails closed)", doc)
		}
	}
}
