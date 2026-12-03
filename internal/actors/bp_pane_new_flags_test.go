// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
)

// BP part B (boat-api, rysh-server boat-api-bp-server): the server starts the
// moved agent inside the guest with
//   rysh_local exec ... '##pane new --json --claude --session-id <sid> [--resume] --cwd <dir>'
// and finds the pane again by its claude.session_id meta. These pin the three
// flags.

const paneNewFlagsSID = "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"

// withPaneCwdRules pins which host's path rules --cwd is checked by: the pane
// is local to the daemon that runs the command, so its host decides. The Boat
// guest is Linux (POSIX); a Windows daemon makes Windows panes.
func withPaneCwdRules(t *testing.T, windows bool) {
	t.Helper()
	old := paneCwdWindows
	paneCwdWindows = windows
	t.Cleanup(func() { paneCwdWindows = old })
}

func TestPaneNewClaudeFlagsParse(t *testing.T) {
	withPaneCwdRules(t, false) // the Boat guest: Linux
	o, err := parsePaneNewClaudeArgs([]string{"--session-id", strings.ToUpper(paneNewFlagsSID), "--resume", "--cwd", "/home/rysh/work/repo", "fix", "the", "--resume", "bug"})
	if err != nil {
		t.Fatal(err)
	}
	if o.SessionID != paneNewFlagsSID || !o.Resume || o.Cwd != "/home/rysh/work/repo" {
		t.Fatalf("options %+v", o)
	}
	// Flags are read only BEFORE the prompt: a later "--resume" is prompt text.
	if o.Prompt != "fix the --resume bug" {
		t.Fatalf("prompt %q", o.Prompt)
	}
	if o, err := parsePaneNewClaudeArgs([]string{"hello", "world"}); err != nil || o.SessionID != "" || o.Prompt != "hello world" {
		t.Fatalf("no flags: %+v %v", o, err)
	}
}

func TestPaneNewClaudeFlagsRefuse(t *testing.T) {
	withPaneCwdRules(t, false) // the Boat guest: Linux
	for name, args := range map[string][]string{
		"bad session id":          {"--session-id", "x; rm -rf ~"},
		"session id missing":      {"--session-id"},
		"resume without an id":    {"--resume"},
		"relative cwd":            {"--cwd", "work/repo"},
		"cwd with ..":             {"--cwd", "/home/rysh/work/../../etc"},
		"cwd not clean":           {"--cwd", "/home/rysh//work"},
		"cwd with a quote":        {"--cwd", "/home/rysh/work/a'b"},
		"cwd with a dollar":       {"--cwd", "/home/rysh/work/$HOME"},
		"cwd missing":             {"--cwd"},
		"cwd too long":            {"--cwd", "/" + strings.Repeat("a", 512)},
		"unknown flag before any": {"--sesion-id", paneNewFlagsSID},
	} {
		if _, err := parsePaneNewClaudeArgs(args); err == nil {
			t.Errorf("%s: %q was accepted", name, args)
		}
	}
}

// WIN-P (desktop G10): on a Windows daemon the pane is a Windows pane, so
// --cwd is a drive-absolute, clean Windows path, with the same plain characters
// plus ':' and '\\' (it is typed into the pane's shell: no space, quote or
// shell metacharacter). A POSIX path is not absolute there.
func TestPaneNewClaudeCwdOnAWindowsHost(t *testing.T) {
	withPaneCwdRules(t, true)
	for _, ok := range []string{`C:\work\repo`, `D:\a.b\c_d-e`, `C:\`} {
		if o, err := parsePaneNewClaudeArgs([]string{"--cwd", ok}); err != nil || o.Cwd != ok {
			t.Errorf("windows: %q refused: %v", ok, err)
		}
	}
	for name, v := range map[string]string{
		"a POSIX path":       "/home/rysh/work/repo",
		"relative":           `work\repo`,
		"drive-relative":     `C:work`,
		"forward slashes":    "C:/work/repo",
		"trailing backslash": `C:\work\`,
		"double backslash":   `C:\work\\repo`,
		"a dot part":         `C:\work\.\repo`,
		"a dotdot part":      `C:\work\..\etc`,
		"a UNC path":         `\\server\share`,
		"a space":            `C:\Program Files`,
		"a quote":            `C:\work\a'b`,
		"an ampersand":       `C:\work&calc`,
		"a percent":          `C:\%USERPROFILE%`,
		"a caret":            `C:\work^x`,
		"a second colon":     `C:\a:b`,
		"too long":           `C:\` + strings.Repeat("a", 512),
		"a leading dash":     `C:\-work`,
		"a dash part":        `C:\work\-x`,
		"a device prefix":    `\\?\C:\work`,
		"a pipe":             `C:\work|x`,
		"a backtick":         "C:\\work`x",
	} {
		if _, err := parsePaneNewClaudeArgs([]string{"--cwd", v}); err == nil {
			t.Errorf("windows %s: %q was accepted", name, v)
		}
	}
}

func TestClaudeLaunchLineResumeAndCwd(t *testing.T) {
	fresh := claudeLaunchLine(claudePaneLaunch{SessionID: paneNewFlagsSID})
	if !strings.Contains(fresh, "claude --session-id "+paneNewFlagsSID) || strings.Contains(fresh, "--resume") || strings.HasPrefix(fresh, "cd ") {
		t.Fatalf("fresh launch: %s", fresh)
	}
	if fresh != claudeLaunchCommand(paneNewFlagsSID, "", "") {
		t.Fatal("claudeLaunchCommand must stay the same line for every existing caller")
	}
	resumed := claudeLaunchLine(claudePaneLaunch{SessionID: paneNewFlagsSID, Resume: true, Cwd: "/home/rysh/work/repo"})
	if !strings.HasPrefix(resumed, "cd '/home/rysh/work/repo' && ") {
		t.Fatalf("the shell must start in --cwd: %s", resumed)
	}
	if !strings.Contains(resumed, "claude --resume "+paneNewFlagsSID) || strings.Contains(resumed, "--session-id "+paneNewFlagsSID) {
		t.Fatalf("resume launch: %s", resumed)
	}
}
