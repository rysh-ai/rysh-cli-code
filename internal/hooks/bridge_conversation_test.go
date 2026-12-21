// SPDX-License-Identifier: Apache-2.0

package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/checkpoint"
)

// CHECKPOINT (sprint 0.2.30): the turn-start checkpoint claude's
// UserPromptSubmit hook takes also marks where the conversation stood, so
// ##checkpoint rewind can put the conversation back with the files.

const bridgeSID = "11111111-2222-4333-8444-555555555555"

func convRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q", "-b", "main").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo
}

func convTranscript(t *testing.T, name string, uuids ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	var b bytes.Buffer
	for _, u := range uuids {
		line, _ := json.Marshal(map[string]string{"type": "user", "uuid": u, "sessionId": bridgeSID})
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func emitPrompt(t *testing.T, repo, sid, transcript string) {
	t.Helper()
	in, _ := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "cwd": repo,
		"session_id": sid, "transcript_path": transcript, "prompt": "do it"})
	var out, errb bytes.Buffer
	if code := Emit(context.Background(), bytes.NewReader(in), &out, &errb, EmitOptions{RyshDir: t.TempDir(), PaneID: "p1"}); code != 0 {
		t.Fatalf("code %d %q", code, errb.String())
	}
	if out.Len() != 0 {
		t.Fatalf("UserPromptSubmit stdout becomes claude context; must be empty: %q", out.String())
	}
}

func newestCheckpoint(t *testing.T, repo string) checkpoint.Checkpoint {
	t.Helper()
	s, err := checkpoint.Open(repo, "p1")
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.List(context.Background())
	if err != nil || len(list) == 0 {
		t.Fatalf("no checkpoint: %v", err)
	}
	return list[0]
}

func TestEmit_UserPromptSubmitMarksTheConversation(t *testing.T) {
	t.Setenv("RYSH_PANE", "")
	repo := convRepo(t)
	tr := convTranscript(t, bridgeSID+".jsonl", "m-1", "m-2")
	emitPrompt(t, repo, bridgeSID, tr)
	want := checkpoint.Conversation{Program: "claude", SessionID: bridgeSID, Message: "m-2"}
	first := newestCheckpoint(t, repo)
	if first.Conversation != want {
		t.Fatalf("mark %+v, want %+v", first.Conversation, want)
	}
	// The next turn, with no file edited, is still its own checkpoint.
	f, _ := os.OpenFile(tr, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"assistant","uuid":"m-3","sessionId":"` + bridgeSID + `"}` + "\n")
	f.Close()
	emitPrompt(t, repo, bridgeSID, tr)
	if got := newestCheckpoint(t, repo); got.Conversation.Message != "m-3" || got.Seq != first.Seq+1 {
		t.Fatalf("second turn: %+v, want a new checkpoint (seq %d) marked m-3", got, first.Seq+1)
	}
}

// The mark is only taken from claude's own transcript for that session: a path
// whose file is not <session_id>.jsonl, a session id that is not a uuid, or a
// transcript that cannot be read leaves the files checkpoint unmarked.
func TestEmit_UserPromptSubmitUnmarkedWhenTheTranscriptIsNotTheSessions(t *testing.T) {
	t.Setenv("RYSH_PANE", "")
	for name, c := range map[string]struct{ sid, file string }{
		"other file name":  {bridgeSID, "other.jsonl"},
		"session not uuid": {"sess-uuid", "sess-uuid.jsonl"},
		"no transcript":    {bridgeSID, ""},
	} {
		repo := convRepo(t)
		tr := ""
		if c.file != "" {
			tr = convTranscript(t, c.file, "m-1")
		}
		emitPrompt(t, repo, c.sid, tr)
		if got := newestCheckpoint(t, repo).Conversation; !got.IsZero() {
			t.Errorf("%s: mark %+v, want none", name, got)
		}
	}
}
