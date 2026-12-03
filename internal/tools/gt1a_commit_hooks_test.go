// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// GT-1a (security-lead ledger 328): the git_commit tool runs the repository's
// own commit hooks (the user's pre-commit checks) only in a trusted workspace.
func gt1aRepo(t *testing.T) (repo, marker string) {
	wintest.NeedTool(t, "git") // G10: the Windows host has no git; a stated skip, never a pass
	t.Helper()
	repo = t.TempDir()
	marker = filepath.Join(t.TempDir(), "hook-ran")
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "t"}, {"config", "user.email", "t@t"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo, marker
}

func gt1aCommit(t *testing.T, tool *GitCommitTool) {
	t.Helper()
	params, _ := json.Marshal(map[string]any{"message": "m", "files": []string{"a.txt"}})
	if _, err := tool.Execute(context.Background(), params); err != nil {
		t.Fatal(err)
	}
}

func TestGT1aCommitHooksRunOnlyWhenTrusted(t *testing.T) {
	repo, marker := gt1aRepo(t)
	gt1aCommit(t, NewGitCommitTool(repo).WithWorkspaceTrust(func() bool { return true }))
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("a trusted workspace's pre-commit hook did not run")
	}

	repo2, marker2 := gt1aRepo(t)
	gt1aCommit(t, NewGitCommitTool(repo2).WithWorkspaceTrust(func() bool { return false }))
	if _, err := os.Stat(marker2); err == nil {
		t.Fatal("an untrusted workspace's pre-commit hook ran")
	}

	repo3, marker3 := gt1aRepo(t)
	gt1aCommit(t, NewGitCommitTool(repo3))
	if _, err := os.Stat(marker3); err == nil {
		t.Fatal("with no trust check, hooks must stay off")
	}
}
