// SPDX-License-Identifier: Apache-2.0

package checkpoint

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// CHECKPOINT (sprint 0.2.30): rewind a pane to an earlier checkpoint, files
// AND conversation. A turn-start checkpoint records where the conversation
// stood; a rewind forks the claude transcript at that entry.

const (
	convSID  = "11111111-2222-4333-8444-555555555555"
	convSID2 = "66666666-7777-4888-9999-aaaaaaaaaaaa"
	convNew  = "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"
)

func TestSaveTurnRecordsConversation(t *testing.T) {
	dir := newRepo(t)
	s := open(t, dir, "p1")
	conv := Conversation{Program: "claude", SessionID: convSID, Message: "m-3"}
	cp, created, err := s.SaveTurn(context.Background(), "turn start (claude prompt)", conv)
	if err != nil || !created {
		t.Fatalf("SaveTurn: created=%v err=%v", created, err)
	}
	if cp.Conversation != conv {
		t.Errorf("returned mark %+v, want %+v", cp.Conversation, conv)
	}
	list, err := s.List(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("List: %d err %v", len(list), err)
	}
	if list[0].Conversation != conv {
		t.Errorf("listed mark %+v, want %+v", list[0].Conversation, conv)
	}
	if list[0].Label != "turn start (claude prompt)" {
		t.Errorf("label %q: the mark must not change the label", list[0].Label)
	}
}

// A turn that edited no file still moved the conversation: it gets its own
// checkpoint, or it could never be rewound to. The same tree AND mark dedupe.
func TestSaveTurnNewMarkOnSameTreeIsANewCheckpoint(t *testing.T) {
	dir := newRepo(t)
	s := open(t, dir, "p1")
	ctx := context.Background()
	a := Conversation{Program: "claude", SessionID: convSID, Message: "m-1"}
	b := Conversation{Program: "claude", SessionID: convSID, Message: "m-2"}
	if _, created, err := s.SaveTurn(ctx, "t1", a); err != nil || !created {
		t.Fatalf("first: created=%v err=%v", created, err)
	}
	if _, created, err := s.SaveTurn(ctx, "t2", b); err != nil || !created {
		t.Fatalf("same tree, new mark: created=%v err=%v, want a new checkpoint", created, err)
	}
	if _, created, err := s.SaveTurn(ctx, "t2 again", b); err != nil || created {
		t.Fatalf("same tree, same mark: created=%v err=%v, want the newest returned", created, err)
	}
	list, _ := s.List(ctx)
	if len(list) != 2 || list[0].Conversation != b || list[1].Conversation != a {
		t.Fatalf("list %+v, want [b a]", list)
	}
}

// A plain Save (agent exit, ##checkpoint save) carries no mark.
func TestPlainSaveCarriesNoConversation(t *testing.T) {
	dir := newRepo(t)
	s := open(t, dir, "p1")
	cp, _, err := s.Save(context.Background(), "manual")
	if err != nil {
		t.Fatal(err)
	}
	if !cp.Conversation.IsZero() {
		t.Errorf("plain save has mark %+v", cp.Conversation)
	}
}

// The mark goes into a commit message: a value that could forge another
// trailer line or name a path is refused, and nothing is stored.
func TestSaveTurnRefusesABadMark(t *testing.T) {
	ctx := context.Background()
	for _, c := range []Conversation{
		{Program: "claude", SessionID: "not-a-uuid", Message: "m-1"},
		{Program: "claude", SessionID: convSID, Message: "m-1\nrysh-conversation: claude " + convSID2 + " x"},
		{Program: "claude", SessionID: convSID, Message: ""},
		{Program: "sh -c x", SessionID: convSID, Message: "m-1"},
	} {
		dir := newRepo(t)
		s := open(t, dir, "p1")
		if _, _, err := s.SaveTurn(ctx, "t", c); err == nil {
			t.Errorf("mark %+v accepted", c)
		}
		if list, _ := s.List(ctx); len(list) != 0 {
			t.Errorf("mark %+v: %d checkpoint(s) stored", c, len(list))
		}
	}
}

func writeTranscript(t *testing.T, dir, sid string, uuids ...string) string {
	t.Helper()
	var b strings.Builder
	prev := ""
	for i, u := range uuids {
		line, _ := json.Marshal(map[string]any{
			"type": "user", "uuid": u, "parentUuid": prev, "sessionId": sid,
			"message": map[string]any{"role": "user", "content": "turn " + string(rune('a'+i))},
		})
		b.Write(line)
		b.WriteByte('\n')
		prev = u
	}
	p := filepath.Join(dir, sid+".jsonl")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLastTranscriptMessage(t *testing.T) {
	dir := t.TempDir()
	p := writeTranscript(t, dir, convSID, "m-1", "m-2", "m-3")
	// A trailing entry without a uuid (claude writes summaries like this) is
	// not a place to rewind to.
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"type":"summary","summary":"x","leafUuid":"m-3"}` + "\n")
	f.Close()
	got, err := LastTranscriptMessage(p)
	if err != nil || got != "m-3" {
		t.Fatalf("LastTranscriptMessage = %q, %v; want m-3", got, err)
	}
	empty := filepath.Join(dir, "empty.jsonl")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LastTranscriptMessage(empty); err == nil {
		t.Error("an empty transcript gave a mark")
	}
}

func TestForkClaudeTranscriptCutsAtTheMark(t *testing.T) {
	dir := t.TempDir()
	src := writeTranscript(t, dir, convSID, "m-1", "m-2", "m-3", "m-4", "m-5")
	before, _ := os.ReadFile(src)
	dst, err := ForkClaudeTranscript(src, "m-3", convNew)
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	if dst != filepath.Join(dir, convNew+".jsonl") {
		t.Errorf("fork written to %s, want next to the source as %s.jsonl", dst, convNew)
	}
	after, _ := os.ReadFile(src)
	if string(after) != string(before) {
		t.Error("the source transcript was changed")
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("fork has %d entries, want 3 (m-1..m-3)", len(lines))
	}
	srcLines := strings.Split(string(before), "\n")
	for i, l := range lines {
		var got, want map[string]any
		if err := json.Unmarshal([]byte(l), &got); err != nil {
			t.Fatalf("entry %d: %v", i, err)
		}
		if err := json.Unmarshal([]byte(srcLines[i]), &want); err != nil {
			t.Fatal(err)
		}
		if got["sessionId"] != convNew {
			t.Errorf("entry %d sessionId %v, want the fork's id", i, got["sessionId"])
		}
		delete(got, "sessionId")
		delete(want, "sessionId")
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		if string(g) != string(w) {
			t.Errorf("entry %d changed beyond sessionId:\n got %s\nwant %s", i, g, w)
		}
	}
}

func TestForkClaudeTranscriptRefuses(t *testing.T) {
	dir := t.TempDir()
	src := writeTranscript(t, dir, convSID, "m-1", "m-2")
	for _, c := range []struct{ name, msg, id string }{
		{"mark not in the transcript", "m-9", convNew},
		{"new id not a uuid", "m-1", "../escape"},
		{"new id equals the source", "m-1", convSID},
	} {
		if _, err := ForkClaudeTranscript(src, c.msg, c.id); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
	if exists(dir, convNew+".jsonl") || exists(filepath.Dir(dir), "escape.jsonl") {
		t.Error("a refused fork left a file")
	}
	// An existing session file is never overwritten.
	writeTranscript(t, dir, convSID2, "x-1")
	if _, err := ForkClaudeTranscript(src, "m-1", convSID2); err == nil {
		t.Error("fork over an existing session accepted")
	}
	if got := readT(t, dir, convSID2+".jsonl"); !strings.Contains(got, `"x-1"`) {
		t.Error("an existing session file was overwritten")
	}
}
