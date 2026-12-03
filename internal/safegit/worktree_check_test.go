// SPDX-License-Identifier: Apache-2.0

package safegit

import (
	"os"
	"path/filepath"
	"testing"
)

// CC1-F1: whether a directory is in a git work tree is answered without
// running git (on a clean Mac /usr/bin/git pops the developer-tools
// installer): a .git directory or file in it or any parent.
func TestInWorkTreeNeedsNoGit(t *testing.T) {
	t.Setenv("GIT_DIR", "")
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	deep := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(root, "linked")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+repo+"/.git/worktrees/linked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(root, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]bool{repo: true, deep: true, wt: true, plain: false} {
		if got := InWorkTree(dir); got != want {
			t.Errorf("InWorkTree(%s) = %v, want %v", dir, got, want)
		}
	}
	t.Setenv("GIT_DIR", filepath.Join(repo, ".git"))
	if !InWorkTree(plain) {
		t.Error("GIT_DIR set: git would use it, so the answer is yes")
	}
}
