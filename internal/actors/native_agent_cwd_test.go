// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// `##claude --cwd <dir>`: a supervisor starting an agent in a pane it did not
// cd itself names the directory on the launch line, and that directory — not
// the pane shell's last-prompt cwd — is what the line cd's into and what
// agent.cwd records. The property everything here protects: the directory an
// agent starts in is a fact the caller stated, never a guess, or the agent does
// not start at all.

func TestCwdFlagIsStrippedFromAnyPositionAndForm(t *testing.T) {
	// The directory must be absolute on the host OS (C:\... on Windows, G10 r6).
	repo, w := wintest.AbsPath("/work/repo"), wintest.AbsPath("/w")
	cases := []struct {
		args     []string
		dir      string
		wantRest []string
	}{
		{[]string{"--cwd", repo}, repo, nil},
		{[]string{"--model", "opus", "--cwd=" + repo}, repo, []string{"--model", "opus"}},
		{[]string{"--cwd", w, "--permission-mode", "default"}, w, []string{"--permission-mode", "default"}},
		{[]string{"--model", "opus"}, "", []string{"--model", "opus"}},
		{nil, "", nil},
	}
	for _, c := range cases {
		rest, dir, err := nativeAgentStripCwd(c.args)
		if err != nil {
			t.Errorf("%v: %v", c.args, err)
			continue
		}
		if dir != c.dir {
			t.Errorf("%v: dir = %q, want %q", c.args, dir, c.dir)
		}
		if strings.Join(rest, " ") != strings.Join(c.wantRest, " ") {
			t.Errorf("%v: rest = %v, want %v — a rysh flag must never reach the CLI", c.args, rest, c.wantRest)
		}
	}
}

// The directory decides where the agent's sessions live and where a resume
// lands. Every doubt about it is a refusal, never a guess: no value, a value
// that is another flag, twice, relative, unclean, or a character the shell
// would read (the same rule as `##pane new --claude --cwd`).
func TestCwdFlagRefusals(t *testing.T) {
	for _, args := range [][]string{
		{"--cwd"},
		{"--cwd="},
		{"--cwd", "--model"},
		{"--cwd", "/a", "--cwd", "/b"},
		{"--cwd", "repo"},
		{"--cwd", "./repo"},
		{"--cwd", "/work/../etc"},
		{"--cwd", "/work/my repo"},
		{"--cwd", "/work/$HOME"},
		{"--cwd", "/w;rm -rf /"},
	} {
		if _, _, err := nativeAgentStripCwd(args); err == nil {
			t.Errorf("%v: accepted", args)
		}
	}
	// A near-miss belongs to the CLI and passes through untouched.
	rest, dir, err := nativeAgentStripCwd([]string{"--cwdx", "/a"})
	if err != nil || dir != "" || len(rest) != 2 {
		t.Errorf("near-miss was swallowed: rest=%v dir=%q err=%v", rest, dir, err)
	}
}

// Without the flag nothing moves: the shell is where the user put it, the line
// gets no cd, and the pane's own cwd is recorded. With it, the flag's directory
// is the fact in all three places — the recorded cwd, its source, and the cd on
// the line.
func TestTheCwdFlagBeatsThePaneShellCwd(t *testing.T) {
	dir, source, line := nativeAgentLaunchCwd("", "/pane/shell", "osc7")
	if dir != "/pane/shell" || source != "osc7" || line != "" {
		t.Errorf("no flag: got %q %q line=%q", dir, source, line)
	}
	dir, source, line = nativeAgentLaunchCwd("/named/by/caller", "/pane/shell", "osc7")
	if dir != "/named/by/caller" || source != "flag" || line != "/named/by/caller" {
		t.Errorf("flag: got %q %q line=%q", dir, source, line)
	}
	if note := nativeAgentCwdNote("flag"); !strings.Contains(note, nativeAgentCwdFlag) {
		t.Errorf("the directory line must say the flag chose it: %q", note)
	}
}

// A launch line given a directory cd's into it first, through the same
// missing-directory guard a resume uses: a directory that is gone starts
// nothing (nativeAgentInDir).
func TestALaunchWithACwdEntersItFirst(t *testing.T) {
	cmd := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: goodSID, Cwd: "/work/repo"})
	if want := nativeAgentInDir("/work/repo", nativeAgentClaude, ""); !strings.HasPrefix(cmd, want) {
		t.Errorf("launch with --cwd must cd first: %q", cmd)
	}
	if !strings.Contains(cmd, "claude --session-id "+goodSID) {
		t.Errorf("it is still a launch, not a resume: %q", cmd)
	}
}

// claude's own session selectors are rysh's to put on the line. One typed by
// the user would put two on it, and claude exits on the duplicate — after the
// pane was stamped and, with --fresh-session, after the old transcript was
// moved. So it is refused up front, and the refusal names the rysh spelling.
func TestClaudeSessionFlagsAreRefused(t *testing.T) {
	for _, args := range [][]string{
		{"--session-id", goodSID},
		{"--session-id=" + goodSID},
		{"--model", "opus", "--resume", goodSID},
		{"-r", goodSID},
		{"--continue"},
		{"-c"},
	} {
		why := nativeAgentSessionFlagRefusal(nativeAgentClaude, args)
		if why == "" {
			t.Errorf("%v: accepted", args)
			continue
		}
		for _, hint := range []string{"new", "--fresh-session"} {
			if !strings.Contains(why, hint) {
				t.Errorf("%v: the refusal must name %s: %q", args, hint, why)
			}
		}
	}
	if why := nativeAgentSessionFlagRefusal(nativeAgentClaude, []string{"--model", "opus", "--permission-mode", "default"}); why != "" {
		t.Errorf("ordinary flags refused: %q", why)
	}
	// codex: `resume` is a subcommand and -c is --config; nothing to refuse.
	if why := nativeAgentSessionFlagRefusal(nativeAgentCodex, []string{"-c", "model=o3"}); why != "" {
		t.Errorf("codex -c is its --config, not a session flag: %q", why)
	}
}

// The refusals happen BEFORE the pane is touched. This drives the real handler
// on a WorkspaceActor with no transport at all: reaching the foreground probe
// would panic, so returning an error proves the check ran first — and the
// transcript under the pane id is still where it was.
func TestARefusedCwdOrSessionFlagChangesNothing(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	proj := filepath.Join(cfg, "projects", "-work")
	os.MkdirAll(proj, 0o755)
	transcript := filepath.Join(proj, promptTestPane+".jsonl")
	os.WriteFile(transcript, []byte("{}\n"), 0o600)

	w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
	for name, args := range map[string][]string{
		"relative cwd":      {"--cwd", "repo"},
		"cwd twice":         {"--cwd", "/a", "--cwd", "/b"},
		"cwd with no value": {"--fresh-session", "--cwd"},
		"session id":        {"--fresh-session", "--session-id", goodSID},
		"resume":            {"--resume", goodSID},
	} {
		var out strings.Builder
		err := w.handleNativeAgentCommand(&out, promptTestPane, nativeAgentClaude, args)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
		if !strings.Contains(out.String(), "nothing was started and nothing was changed") {
			t.Errorf("%s: the refusal must say nothing changed:\n%s", name, out.String())
		}
		if _, serr := os.Stat(transcript); serr != nil {
			t.Fatalf("%s: the old transcript was moved by a refused launch: %v", name, serr)
		}
	}
}
