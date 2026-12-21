// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// N-5 r10 (security-lead-rysh-code row 15887). LOW-1: a typed ##claude in ANY
// pane whose conversation is a recorded reviewer's is refused, mark or not.
// LOW-2: a record with a bad or blank id names no reviewer and is skipped; an
// unreadable one still fails closed.

func TestTypedClaudeNeverResumesAReviewerSession(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	proj := filepath.Join(cfg, "projects", "-work")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(proj, goodSID+".jsonl")
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ryshDir, _ := rvState(t)
	w := &WorkspaceActor{cfg: config.Config{RyshDir: ryshDir}}
	// The pane id is the session id when no claude.session_id is stamped: this
	// pane's conversation is the reviewer's. The actor has no publisher, so any
	// pane call (the probe, then the launch) panics: the refusal must come
	// before all of them. The record says whether the first was the probe.
	for _, args := range [][]string{nil, {"--fresh-session"}} {
		var out strings.Builder
		var err error
		probed := false
		reached := func() (reached bool) {
			defer func() {
				if recover() != nil {
					reached = true // it went on to a pane call
					probed = strings.Contains(string(debug.Stack()), "nativeAgentForeground")
				}
			}()
			err = w.handleNativeAgentCommand(&out, goodSID, nativeAgentClaude, args)
			return false
		}()
		if reached || err == nil || !strings.Contains(out.String(), "nothing was started and nothing was changed") {
			t.Errorf("##claude %v in a pane holding a reviewer session: reached a pane call %v (the probe %v), err %v\n%s", args, reached, probed, err, out.String())
		}
		if _, serr := os.Stat(transcript); serr != nil {
			t.Fatalf("##claude %v moved the reviewer transcript: %v", args, serr)
		}
	}
}

func TestStrayReviewerRecordsDoNotStopAPlainResume(t *testing.T) {
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	ryshDir, state := rvState(t)
	for name, body := range map[string]string{"pr-8-" + rpHead + ".session": "not-a-session-id\n", "pr-9-" + rpHead + ".session": ""} {
		if err := os.WriteFile(filepath.Join(state, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plan := func() map[string]string {
		d, _, _ := nativeResumePlanWith(rvPanes(), func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil, nativeSandboxPolicy{RyshDir: ryshDir})
		got := map[string]string{}
		for _, x := range d {
			got[x.PaneID] = x.Command
		}
		return got
	}
	got := plan()
	if c := got["plain"]; !strings.Contains(c, "claude --resume "+rvOther) {
		t.Errorf("a stray record stopped a plain resume:\n%s", c)
	}
	if c := got["crafted"]; !strings.Contains(c, "--read-root") {
		t.Errorf("a stray record hid the reviewer record:\n%s", c)
	}

	// An unreadable record may be anyone's: nothing is resumed past it.
	locked := filepath.Join(state, "pr-10-"+rpHead+".session")
	if err := os.WriteFile(locked, []byte(rvOther+"\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o600) })
	if c := plan()["plain"]; strings.Contains(c, "claude --") {
		t.Errorf("a plain pane resumed past an unreadable reviewer record:\n%s", c)
	}
}
