// SPDX-License-Identifier: Apache-2.0

// Package safegit builds every git command rysh runs on its own in a
// workspace (GT-1, security-lead ledger 328). A repository's .git/config can
// name commands for git to run — core.fsmonitor, hooks, a pager, an external
// diff or textconv — and a directory that did not come from a clean clone can
// carry one. These flags switch each of them off, and no network transport
// is allowed. Filter drivers (clean/smudge/process) cannot be switched off by
// one flag; git that runs them is gated by workspace trust (GT-2).
package safegit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
)

// globalArgs come before the subcommand; hooksOff is added unless the caller
// may run the repository's hooks (CommandWithHooks).
var globalArgs = []string{
	"-c", "core.fsmonitor=false",
	"-c", "core.pager=cat",
	"-c", "protocol.allow=never",
	"--no-pager",
}

var hooksOff = []string{"-c", "core.hooksPath=/dev/null"}

// twoArgOptions are global options whose value is the next argument (GT-1c):
// that value must not be taken for the subcommand.
var twoArgOptions = map[string]bool{"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true}

// noExternal subcommands also get --no-ext-diff --no-textconv.
var noExternal = map[string]bool{"diff": true, "log": true, "show": true}

// Args returns the full argv (after "git") for args, hooks off.
func Args(args ...string) []string { return argv(true, args) }

func argv(noHooks bool, args []string) []string {
	out := append([]string{}, globalArgs...)
	if noHooks {
		out = append(out, hooksOff...)
	}
	// Find the subcommand: the first argument that is not a global option
	// (-C <dir>, -c <k=v>, --git-dir=…, …) the caller passed.
	i := 0
	for i < len(args) {
		a := args[i]
		if twoArgOptions[a] {
			i += 2
			continue
		}
		if len(a) > 1 && a[0] == '-' {
			i++
			continue
		}
		break
	}
	if i < len(args) && noExternal[args[i]] {
		out = append(out, args[:i+1]...)
		out = append(out, "--no-ext-diff", "--no-textconv")
		return append(out, args[i+1:]...)
	}
	return append(out, args...)
}

// Environ is env with GIT_TERMINAL_PROMPT=0 added, for callers that build
// their own environment.
func Environ(env []string) []string {
	return append(append([]string{}, env...), "GIT_TERMINAL_PROMPT=0")
}

// Command is exec.CommandContext for git with the safe flags and
// environment. A caller that sets cmd.Env itself passes it through Environ.
func Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", argv(true, args)...)
	cmd.Env = Environ(os.Environ())
	return cmd
}

// CommandWithHooks is Command that lets the repository's hooks run (GT-1a):
// only for git the user asked for in a workspace they trust (the git_commit
// tool), so their own pre-commit checks still run. Every other flag stays.
func CommandWithHooks(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", argv(false, args)...)
	cmd.Env = Environ(os.Environ())
	return cmd
}

// InWorkTree reports whether dir (or a parent) holds a .git entry, or GIT_DIR
// is set: the cases where running git in dir can find a repository. It runs
// no git: on a clean Mac /usr/bin/git is a stub that pops the Command Line
// Developer Tools installer (CC1-F1), so callers ask this first.
func InWorkTree(dir string) bool {
	if os.Getenv("GIT_DIR") != "" {
		return true
	}
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return true // cannot tell: let git answer
	}
	for d := abs; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return true
		}
		if parent := filepath.Dir(d); parent == d {
			return false
		}
	}
}
