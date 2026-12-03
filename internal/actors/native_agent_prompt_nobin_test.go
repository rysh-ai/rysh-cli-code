// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// FAIL CLOSED ON A HOST WITHOUT RYSH TOO. The scrubbed line ends in
// `|| test -x BIN || env -u … claude "$prompt"`, and `&&`/`||` chain left to
// right: without the grouping, a prompt that cannot be read fell through to
// the static fallback and started claude with an EMPTY prompt there.
func TestThePromptLineFailsClosedWithoutTheRyshBinary(t *testing.T) {
	withAgentBinary(t, filepath.Join(t.TempDir(), "no-rysh-here"))
	for _, sh := range []string{"bash", "zsh", "sh"} {
		shPath, err := exec.LookPath(sh)
		if err != nil {
			continue
		}
		t.Run(sh, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			os.MkdirAll(bin, 0o755)
			argv := filepath.Join(dir, "argv")
			fake := "#!/bin/sh\nfor a; do last=$a; done\nprintf '%s' \"$last\" > " + shellQuote(argv) + "\n"
			os.WriteFile(filepath.Join(bin, "claude"), []byte(fake), 0o755)
			staged, err := stageNativeAgentPrompt(filepath.Join(dir, "stage"), promptTestPane, []byte("step 3\n"))
			if err != nil {
				t.Fatal(err)
			}
			line := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: promptTestPane, PromptFile: staged})
			if strings.Contains(line, "exec-clean") && !strings.Contains(line, "test -x") {
				t.Fatalf("line has no fallback branch to test:\n%s", line)
			}
			run := func() {
				env := append(os.Environ(), "PATH="+bin+":/usr/bin:/bin")
				if timedOut, stall := runShellLineGated(shPath, line, env, slowHostWait, filepath.Join(t.TempDir(), "m")); timedOut {
					if stall != "" {
						t.Skipf("%s; shell line did not finish in %v", stall, slowHostWait)
					}
					failOrSkipUnderLoad(t, "shell line did not finish in %v\nline: %s", slowHostWait, line)
				}
			}
			run() // readable: the fallback starts claude with the prompt
			if got, err := os.ReadFile(argv); err != nil || string(got) != "step 3" {
				t.Fatalf("fallback launch: argv %q, %v\nline: %s", got, err, line)
			}
			os.Remove(argv)
			run() // the copy is gone: nothing may start
			if _, err := os.Stat(argv); !os.IsNotExist(err) {
				t.Errorf("claude started with an unreadable prompt on a host without rysh\nline: %s", line)
			}
		})
	}
}

// Every test that sets the binary restores it (the -count=2 leak).
func TestNoTestLeavesTheAgentBinarySet(t *testing.T) {
	call := regexp.MustCompile(`agentenv\.SetBinaryForTest\(`)
	files, _ := filepath.Glob("*_test.go")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if f == "agent_binary_helper_test.go" {
			continue // withAgentBinary itself
		}
		if n := len(call.FindAll(b, -1)); n > 0 {
			t.Errorf("%s calls agentenv.SetBinaryForTest %d time(s); use withAgentBinary(t, …), which restores it", f, n)
		}
	}
}
