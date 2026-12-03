// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A resume with a cwd on a host WITHOUT rysh: the dir line is
// `test -d D || printf hint; test -d D && cd D && <typed line>`, and the
// typed line ends in `|| test -x BIN || env -u … agent`. Before the guard,
// a missing D fell through to that fallback and started the agent in the
// WRONG directory (cli-core, option b). Each shell present runs it; fish is
// stated NOT RUN when absent.
func TestADirLineStartsNothingWhenTheDirIsMissingWithoutTheRyshBinary(t *testing.T) {
	withAgentBinary(t, filepath.Join(t.TempDir(), "no-rysh-here"))
	ran := 0
	// One hung line costs slowHostWait; the next ones would hang the same way
	// and, 8 subtests deep, take the package past its timeout (session-persist,
	// 11-22). After one, the rest are not run.
	hung := ""
	for _, sh := range []string{"bash", "zsh", "sh", "fish"} {
		shPath, err := exec.LookPath(sh)
		if err != nil {
			t.Logf("%s: NOT RUN (not installed)", sh)
			continue
		}
		ran++
		for _, kind := range []string{nativeAgentClaude, nativeAgentCursor} {
			t.Run(sh+"/"+kind, func(t *testing.T) {
				if hung != "" {
					t.Skipf("NOT RUN: an earlier line in this test hung (%s)", hung)
				}
				dir := t.TempDir()
				bin := filepath.Join(dir, "bin")
				os.MkdirAll(bin, 0o755)
				where := filepath.Join(dir, "where")
				fake := "#!/bin/sh\npwd > " + shellQuote(where) + "\n"
				for _, name := range []string{"claude", "cursor-agent"} {
					os.WriteFile(filepath.Join(bin, name), []byte(fake), 0o755)
				}
				work := filepath.Join(dir, "work")
				os.MkdirAll(work, 0o755)
				run := func(cwd string) string {
					line := nativeAgentCommand(nativeAgentSpec{Kind: kind, Resume: true, Cwd: cwd})
					env := append(os.Environ(), "PATH="+bin+":/usr/bin:/bin")
					if timedOut, stall := runShellLineStarted(shPath, line, env, slowHostWait, filepath.Join(t.TempDir(), "m")); timedOut {
						hung = t.Name()
						if stall != "" {
							t.Skipf("%s; shell line did not finish in %v", stall, slowHostWait)
						}
						failOrSkipUnderLoad(t, "shell line did not finish in %v\nline: %s", slowHostWait, line)
					}
					return line
				}
				line := run(work) // present: the fallback starts the agent there
				got, err := os.ReadFile(where)
				if err != nil {
					t.Fatalf("the agent did not start in a present dir: %v\nline: %s", err, line)
				}
				if r, _ := filepath.EvalSymlinks(work); strings.TrimSpace(string(got)) != r && strings.TrimSpace(string(got)) != work {
					t.Errorf("the agent started in %q, want %q", got, work)
				}
				os.Remove(where)
				line = run(filepath.Join(dir, "gone")) // missing: nothing starts
				if b, err := os.ReadFile(where); err == nil {
					t.Errorf("the agent started in %q although its directory is missing\nline: %s", b, line)
				}
			})
		}
	}
	if ran == 0 {
		t.Skip("no shell to run the line in")
	}
}
