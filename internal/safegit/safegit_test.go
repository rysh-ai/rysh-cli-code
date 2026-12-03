// SPDX-License-Identifier: Apache-2.0

package safegit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// GT-1 (security-lead ledger 328): git that rysh runs on its own in a
// workspace must not run what the repository's own .git/config names.
// Each planted command touches a marker; none may appear.

func plain(t *testing.T, dir string, args ...string) {
	wintest.NeedTool(t, "git") // G10: the Windows host has no git; a stated skip, never a pass
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func planted(t *testing.T) (repo, marks string) {
	t.Helper()
	repo, marks = t.TempDir(), t.TempDir()
	plain(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plain(t, repo, "add", "a.txt")
	plain(t, repo, "commit", "-q", "-m", "init")
	hooks := filepath.Join(repo, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"pre-commit", "post-commit", "post-checkout"} {
		if err := os.WriteFile(filepath.Join(hooks, h), []byte("#!/bin/sh\ntouch '"+filepath.Join(marks, "hook-"+h)+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	plain(t, repo, "config", "core.fsmonitor", "touch '"+filepath.Join(marks, "fsmonitor")+"'; echo")
	plain(t, repo, "config", "core.hooksPath", hooks)
	plain(t, repo, "config", "core.pager", "touch '"+filepath.Join(marks, "pager")+"'; cat")
	plain(t, repo, "config", "diff.external", filepath.Join(marks, "extdiff.sh"))
	if err := os.WriteFile(filepath.Join(marks, "extdiff.sh"), []byte("#!/bin/sh\ntouch '"+filepath.Join(marks, "extdiff")+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo, marks
}

func TestSafeGitRunsNothingTheRepoNames(t *testing.T) {
	repo, marks := planted(t)
	ctx := context.Background()
	for _, args := range [][]string{
		{"status", "--porcelain"},
		{"diff"},
		{"log", "-p", "-1"},
		{"show", "HEAD"},
		{"ls-files", "--others"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-am", "x"},
	} {
		cmd := Command(ctx, args...)
		cmd.Dir = repo
		_, _ = cmd.CombinedOutput()
	}
	ents, _ := os.ReadDir(marks)
	for _, e := range ents {
		if e.Name() != "extdiff.sh" {
			t.Errorf("git ran a command the repository named: %s", e.Name())
		}
	}
}

func TestSafeGitEnvironment(t *testing.T) {
	cmd := Command(context.Background(), "status")
	found := false
	for _, e := range cmd.Env {
		if e == "GIT_TERMINAL_PROMPT=0" {
			found = true
		}
	}
	if !found {
		t.Fatal("GIT_TERMINAL_PROMPT=0 must be set")
	}
	env := Environ([]string{"PATH=/usr/bin"})
	if len(env) != 2 || env[1] != "GIT_TERMINAL_PROMPT=0" {
		t.Fatalf("Environ: %v", env)
	}
}

// GT-1c: the value of a separated --git-dir / --work-tree is not the
// subcommand.
func TestArgsSkipsSeparatedOptionValues(t *testing.T) {
	has := func(argv []string, w string) bool {
		for _, a := range argv {
			if a == w {
				return true
			}
		}
		return false
	}
	if a := Args("--git-dir", "/r/.git", "diff"); !has(a, "--no-ext-diff") {
		t.Errorf("--git-dir <v> diff: %v", a)
	}
	if a := Args("--work-tree", "diff", "status"); has(a, "--no-ext-diff") {
		t.Errorf("a --work-tree value named diff was taken for the subcommand: %v", a)
	}
	if a := Args("--work-tree", "/w", "log", "-1"); !has(a, "--no-textconv") {
		t.Errorf("--work-tree <v> log: %v", a)
	}
}
