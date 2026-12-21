// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
)

// WIN-P, from a G10 Windows run: every path rysh puts into a pane's POSIX
// shell line (sh/bash/zsh/dash/fish; Git bash or dash on Windows) went through
// filepath.Clean, which on Windows writes '\', and shellQuoteAnyShell spells
// each '\' outside the quotes as \\ - `cd -- 'C:'\\'Windows'\\'SystemTemp'\\'x'`.
// Run there, bash said `test: too many arguments` and dash `unexpected
// operator`. The paths are written with forward slashes instead (C:/x/y),
// which Git bash and dash both take. These tests pin the Windows form on any
// host through the separator seam; on unix the lines stay byte-identical.

// withShellSeparator runs the rest of the test as if on a host whose path
// separator is sep.
func withShellSeparator(t *testing.T, sep rune) {
	t.Helper()
	old := agentenv.SetShellSeparatorForTest(sep)
	t.Cleanup(func() { agentenv.SetShellSeparatorForTest(old) })
}

func noBackslashRun(t *testing.T, what, line string) {
	t.Helper()
	if strings.Contains(line, `'\\'`) {
		t.Errorf("%s: a backslash run is left in the shell line:\n  %s", what, line)
	}
}

func TestAWindowsResumeLineNamesItsDirectoryWithForwardSlashes(t *testing.T) {
	withShellSeparator(t, '\\')
	withAgentBinary(t, `C:\g10\x.test.exe`)
	for _, kind := range []string{nativeAgentClaude, nativeAgentCodex} {
		line := nativeAgentCommand(nativeAgentSpec{
			Kind: kind, SessionID: goodSID, Cwd: `C:\Windows\SystemTemp\x`, Resume: true,
		})
		for _, want := range []string{
			"test -d 'C:/Windows/SystemTemp/x' || printf",
			"its directory C:/Windows/SystemTemp/x is missing",
			"test -d 'C:/Windows/SystemTemp/x' && cd -- 'C:/Windows/SystemTemp/x' && ",
		} {
			if !strings.Contains(line, want) {
				t.Errorf("%s: missing %q in\n  %s", kind, want, line)
			}
		}
		noBackslashRun(t, kind, line)
	}
	// Dropping a trailing '\' is filepath.Clean's on Windows; the Windows run of
	// TestTheDirStopUsesTheCleanedPath checks that half.
	if got, want := nativeAgentDirStop(`C:\w\x`), `test "$PWD" != 'C:/w/x'`; got != want {
		t.Errorf("stop = %q, want %q", got, want)
	}
}

func TestAWindowsPromptLineReadsItsStagedCopyWithForwardSlashes(t *testing.T) {
	withShellSeparator(t, '\\')
	line := nativeAgentWithPrompt("claude", `C:\t\stage\p-1.md`)
	if !strings.Contains(line, `cat -- 'C:/t/stage/p-1.md'`) || !strings.Contains(line, `rm -f -- 'C:/t/stage/p-1.md'`) {
		t.Errorf("prompt line:\n  %s", line)
	}
}

func TestAWindowsFleetResumeCdsWithForwardSlashes(t *testing.T) {
	// The fleet resume stats its directory first, so it must exist here: a
	// name holding a '\' stands in for a Windows path on this host.
	wt := filepath.Join(t.TempDir(), `wt\a`)
	if err := os.Mkdir(wt, 0o755); err != nil {
		t.Skipf("this host cannot hold a backslash in a name: %v", err)
	}
	withShellSeparator(t, '\\')
	line := mustResumeLine(t, fleetAgentPane("pane-w", "codex", wt), "codex", "")
	want := "cd -- " + shellQuote(strings.ReplaceAll(wt, `\`, "/")) + " && "
	if !strings.HasPrefix(line, want) {
		t.Errorf("got\n  %s\nwant prefix\n  %s", line, want)
	}
	noBackslashRun(t, "fleet resume", line)
}

func TestAWindowsCaptureWritesItsFileWithForwardSlashes(t *testing.T) {
	withShellSeparator(t, '\\')
	got := captureCommand(`C:\ws`, "pane-1", "git status")
	for _, want := range []string{"mkdir -p C:/ws/.rysh/captures && ", "> C:/ws/.rysh/captures/pane-1.out 2>&1", ">> C:/ws/.rysh/captures/pane-1.out"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n  %s", want, got)
		}
	}
	if strings.Contains(got, `\`) {
		t.Errorf("a backslash is left in the capture line: %s", got)
	}
}

func TestAWindowsPaneClaudeCwdIsWrittenWithForwardSlashes(t *testing.T) {
	withShellSeparator(t, '\\')
	withAgentBinary(t, `C:\g10\rysh.exe`)
	line := claudeLaunchLine(claudePaneLaunch{SessionID: goodSID, Resume: true, Cwd: `C:\work\repo`, PromptFile: `C:\t\p.md`})
	if !strings.HasPrefix(line, "cd 'C:/work/repo' && test -x 'C:/g10/rysh.exe' && ") {
		t.Errorf("launch line:\n  %s", line)
	}
	if !strings.Contains(line, `"$(cat C:/t/p.md)"`) {
		t.Errorf("prompt file not in forward slashes:\n  %s", line)
	}
	noBackslashRun(t, "pane claude", line)
}

// UNIX IS UNCHANGED: a '\' in a unix name is a name character, not a
// separator, and keeps its any-shell spelling.
func TestUnixShellLinesKeepABackslashInAName(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SKIP on windows (NOT a pass): '\\' is a path separator to the Windows path functions; this pins the unix spelling")
	}
	withShellSeparator(t, '/')
	line := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: goodSID, Cwd: `/tmp/a\b/`, Resume: true})
	if !strings.Contains(line, `cd -- '/tmp/a'\\'b' && `) || !strings.Contains(line, `its directory /tmp/a'\\'b/ is missing`) {
		t.Errorf("unix line changed:\n  %s", line)
	}
	if got := captureCommand(`/w\s`, "p", "x"); !strings.HasPrefix(got, `mkdir -p /w\s/.rysh/captures && `) {
		t.Errorf("unix capture line changed: %s", got)
	}
}

// The claude bridge's --settings file is a path in the same line.
func TestAWindowsBridgeSettingsPathIsWrittenWithForwardSlashes(t *testing.T) {
	withShellSeparator(t, '\\')
	setClaudeBridgeSettings(`C:\w\.rysh\generated\claude-hooks.json`)
	t.Cleanup(func() { setClaudeBridgeSettings("") })
	got := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: goodSID, Resume: true})
	if !strings.Contains(got, "--settings 'C:/w/.rysh/generated/claude-hooks.json'") {
		t.Errorf("bridge settings not in forward slashes:\n  %s", got)
	}
}
