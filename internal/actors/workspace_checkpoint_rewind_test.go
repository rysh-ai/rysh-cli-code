// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/checkpoint"
)

// CHECKPOINT (sprint 0.2.30, design 079 §conversation): ##checkpoint rewind <n>
// puts the files AND the claude conversation back to a marked turn. The
// conversation is a fork cut at the mark under a new session id; the original
// transcript is never changed, and nothing is touched when the rewind cannot
// be done in full.

const (
	rwSID = "11111111-2222-4333-8444-555555555555"
	rwNew = "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"
)

// rewindSetup makes a repo whose newest checkpoint (#1) is a turn start, with
// mark m-2 when marked, a claude transcript holding uuids (none: no file), and
// a.txt edited after the checkpoint. It returns the repo and the projects dir.
func rewindSetup(t *testing.T, marked bool, uuids ...string) (dir, projects string) {
	t.Helper()
	dir = checkpointRepo(t)
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	old := newConversationID
	newConversationID = func() string { return rwNew }
	t.Cleanup(func() { newConversationID = old })
	projects = filepath.Join(home, "projects")
	if len(uuids) > 0 {
		pdir := filepath.Join(projects, "-w-repo")
		if err := os.MkdirAll(pdir, 0o700); err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		for _, u := range uuids {
			line, _ := json.Marshal(map[string]string{"type": "user", "uuid": u, "sessionId": rwSID})
			b.Write(line)
			b.WriteByte('\n')
		}
		if err := os.WriteFile(filepath.Join(pdir, rwSID+".jsonl"), b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := checkpoint.Open(dir, "pane-1")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if marked {
		_, _, err = store.SaveTurn(ctx, "turn start (claude prompt)", checkpoint.Conversation{Program: "claude", SessionID: rwSID, Message: "m-2"})
	} else {
		_, _, err = store.Save(ctx, "turn start (claude prompt)")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, projects
}

func rewind(t *testing.T, dir string, args ...string) (restoreResult, string, error) {
	t.Helper()
	var out strings.Builder
	res, err := runCheckpointCommandResult(context.Background(), &out, dir, "pane-1", append([]string{"rewind"}, args...))
	return res, out.String(), err
}

func readA(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func forks(t *testing.T, projects string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(projects, "*", rwNew+".jsonl"))
	return m
}

func TestCheckpointRewind_ForksTheConversationAndRestoresTheFiles(t *testing.T) {
	dir, projects := rewindSetup(t, true, "m-1", "m-2", "m-3", "m-4")
	res, out, err := rewind(t, dir, "1")
	if err != nil {
		t.Fatalf("rewind: %v\n%s", err, out)
	}
	if !res.Done || res.NewSession != rwNew {
		t.Fatalf("result %+v, want done with new session %s", res, rwNew)
	}
	if got := readA(t, dir); got != "one\n" {
		t.Errorf("a.txt %q, want the checkpoint's %q", got, "one\n")
	}
	f := forks(t, projects)
	if len(f) != 1 {
		t.Fatalf("forked transcripts %v, want one", f)
	}
	if last, err := checkpoint.LastTranscriptMessage(f[0]); err != nil || last != "m-2" {
		t.Errorf("fork ends at %q (%v), want the mark m-2", last, err)
	}
	orig := filepath.Join(filepath.Dir(f[0]), rwSID+".jsonl")
	if last, err := checkpoint.LastTranscriptMessage(orig); err != nil || last != "m-4" {
		t.Errorf("original transcript ends at %q (%v), want it untouched (m-4)", last, err)
	}
	if !strings.Contains(out, "##claude") {
		t.Errorf("rewind does not say how to continue the conversation:\n%s", out)
	}
	// The replaced files are a checkpoint too: the rewind itself can be undone.
	if got, _ := runCP(t, dir, "restore", "1"); !strings.Contains(got, "restored") || readA(t, dir) != "two\n" {
		t.Errorf("the files the rewind replaced are not checkpoint #1: %q a.txt %q", got, readA(t, dir))
	}
}

// Every refusal leaves the files and the claude projects as they were.
func TestCheckpointRewind_RefusesAndTouchesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		marked bool
		uuids  []string
		args   []string
	}{
		"no mark":                {false, []string{"m-1", "m-2"}, []string{"1"}},
		"no transcript":          {true, nil, []string{"1"}},
		"mark not in transcript": {true, []string{"m-5", "m-6"}, []string{"1"}},
		"no such checkpoint":     {true, []string{"m-1", "m-2"}, []string{"9"}},
		"no checkpoint number":   {true, []string{"m-1", "m-2"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir, projects := rewindSetup(t, c.marked, c.uuids...)
			res, out, err := rewind(t, dir, c.args...)
			if err == nil || res.Done {
				t.Fatalf("accepted: %+v\n%s", res, out)
			}
			if got := readA(t, dir); got != "two\n" {
				t.Errorf("a refused rewind changed a.txt to %q", got)
			}
			if f := forks(t, projects); len(f) != 0 {
				t.Errorf("a refused rewind wrote %v", f)
			}
		})
	}
}

func TestCheckpointRewind_InUsageAndRefusedWhileTheAgentRuns(t *testing.T) {
	if !strings.Contains(checkpointUsage, "rewind <n>") {
		t.Errorf("usage lacks rewind: %q", checkpointUsage)
	}
	// claude holds its transcript open while it runs: rewind only a stopped one.
	if rewindBlocked("claude") == "" {
		t.Error("rewind is allowed while claude runs in the pane")
	}
	if why := rewindBlocked(""); why != "" {
		t.Errorf("rewind refused with no agent running: %q", why)
	}
}
