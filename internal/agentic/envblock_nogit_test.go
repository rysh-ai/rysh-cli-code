// SPDX-License-Identifier: Apache-2.0

package agentic

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/worktree"
)

// CC1-F1 (qa CC1-S F-1): outside a git work tree neither the env block nor the
// worktree check runs git, so a clean Mac never sees the developer-tools
// installer just because rysh started.
func TestNoGitRunsOutsideAWorkTree(t *testing.T) {
	fake := t.TempDir()
	log := filepath.Join(fake, "calls")
	if err := os.WriteFile(filepath.Join(fake, "git"), []byte("#!/bin/sh\necho \"$*\" >> '"+log+"'\nexit 128\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GIT_DIR", "")
	plain := t.TempDir()
	if b, dirty := gitBranchAndDirty(plain); b != "" || dirty {
		t.Errorf("gitBranchAndDirty(plain) = %q %v", b, dirty)
	}
	if worktree.IsGitRepo(plain) {
		t.Error("IsGitRepo(plain) = true")
	}
	if b, err := os.ReadFile(log); err == nil {
		t.Fatalf("git ran outside a work tree:\n%s", b)
	}
}
