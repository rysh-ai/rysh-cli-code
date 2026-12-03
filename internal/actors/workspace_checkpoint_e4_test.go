// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// SC-E4: one-click revert. list --json for the buttons, a restore result with
// the files it changed, the note the agent is told, and 024:376 on the path.

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, b)
	}
	return string(b)
}

func TestCheckpointListJSON(t *testing.T) {
	dir := checkpointRepo(t)
	if _, err := runCP(t, dir, "save", "turn", "one"); err != nil {
		t.Fatal(err)
	}
	out, err := runCP(t, dir, "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got []checkpointJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 1 || got[0].N != 1 || got[0].Label != "turn one" || got[0].Time == "" {
		t.Fatalf("list --json = %q (%v) %+v", out, err, got)
	}
	empty := checkpointRepo(t)
	if out, _ := runCP(t, empty, "list", "--json"); strings.TrimSpace(out) != "[]" {
		t.Errorf("no checkpoints must be [] for a UI, got %q", out)
	}
}

func TestCheckpointRestoreResultNamesFilesAndKeepsUserState(t *testing.T) {
	dir := checkpointRepo(t)
	if _, err := runCP(t, dir, "save", "before"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "stash", "list") // the stash must stay as it is
	head, index, stash := gitOut(t, dir, "rev-parse", "HEAD"), gitOut(t, dir, "diff", "--cached", "--stat"), gitOut(t, dir, "stash", "list")

	var out strings.Builder
	res, err := runCheckpointCommandResult(context.Background(), &out, dir, "pane-1", []string{"restore", "1", "--no-tell"})
	if err != nil || !res.Done {
		t.Fatalf("restore: %v %q", err, out.String())
	}
	if !res.NoTell || len(res.Files) != 1 || res.Files[0] != "a.txt" {
		t.Errorf("result = %+v", res)
	}
	if gitOut(t, dir, "rev-parse", "HEAD") != head || gitOut(t, dir, "diff", "--cached", "--stat") != index || gitOut(t, dir, "stash", "list") != stash {
		t.Error("a restore moved HEAD, the index or the stash (024:376)")
	}
	note := restoreNote(res)
	for _, want := range []string{"checkpoint", "a.txt", "Re-read"} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q: %s", want, note)
		}
	}
}

func TestShouldTellAgentAfterRestore(t *testing.T) {
	agent := map[string]string{metaAgentNative: "1", metaAgentKind: "claude"}
	if ok, _ := shouldTellAgent(agent, "claude", false); !ok {
		t.Error("a running agent pane was not told")
	}
	if ok, why := shouldTellAgent(agent, "claude", true); ok || !strings.Contains(why, "--no-tell") {
		t.Errorf("--no-tell: %v %q", ok, why)
	}
	if ok, _ := shouldTellAgent(agent, "", false); ok {
		t.Error("an agent pane with no program running was told")
	}
	if ok, _ := shouldTellAgent(map[string]string{}, "vim", false); ok {
		t.Error("a plain shell running a program was told")
	}
}
