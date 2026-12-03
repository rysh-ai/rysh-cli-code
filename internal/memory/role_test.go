// SPDX-License-Identifier: Apache-2.0

package memory

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenRoleIsIsolated(t *testing.T) {
	dir := t.TempDir()
	ops, err := OpenRole(dir, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, DirName, "roles", "ops", EntriesDir); ops.Dir() != want {
		t.Errorf("Dir = %s, want %s", ops.Dir(), want)
	}
	if _, err := ops.Add(KindFact, "The test company is Acme Test Ltd.", "ops", nil); err != nil {
		t.Fatal(err)
	}
	// A new handle (a restart) reads it back.
	again, _ := OpenRole(dir, "ops")
	if got, _ := again.List(nil); len(got) != 1 || !strings.Contains(got[0].Text, "Acme Test Ltd") {
		t.Fatalf("ops after reopen = %+v", got)
	}
	mkt, _ := OpenRole(dir, "marketing")
	if got, _ := mkt.List(nil); len(got) != 0 {
		t.Errorf("marketing sees ops memory: %+v", got)
	}
	if got, _ := Open(dir).List(nil); len(got) != 0 {
		t.Errorf("the workspace store sees role memory: %+v", got)
	}
}

func TestOpenRoleRefusesBadNames(t *testing.T) {
	for _, bad := range []string{"", "..", "../x", "a/b", "Ops Team", strings.Repeat("a", 41), ".hidden"} {
		if _, err := OpenRole(t.TempDir(), bad); err == nil {
			t.Errorf("OpenRole(%q) accepted", bad)
		}
	}
}
