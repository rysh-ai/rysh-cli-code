// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"path/filepath"
	"reflect"
	"testing"
)

// TEAM-INSIGHTS "agent hours" (sprint 0.2.30 row C): a transcript is one
// agent session; each five-minute slot in which it wrote a reply is five
// active minutes. Two sessions busy in the same slot count twice (two agents
// working), a reply copied into a second file counts once, and a day is a UTC
// day like the rows.
func TestActivityIsFiveMinuteSlotsPerTranscript(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"),
		userLine("2026-11-21T10:00:00Z", "hello"),
		claudeReply("2026-11-20T23:59:00Z", "msg_0", "req_0", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "late"),
		claudeReply("2026-11-21T10:00:10Z", "msg_1", "req_1", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "a"),
		claudeReply("2026-11-21T10:03:00Z", "msg_2", "req_2", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "b"),
		claudeReply("2026-11-21T10:07:00Z", "msg_3", "req_3", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "c"),
	)
	writeFile(t, filepath.Join(dir, "-proj", "s2.jsonl"),
		claudeReply("2026-11-21T10:00:10Z", "msg_1", "req_1", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "a copy"),
		claudeReply("2026-11-21T10:01:00Z", "msg_4", "req_4", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "d"),
	)
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	want := []ActivityDay{{Day: "2026-11-20", Seconds: 300}, {Day: "2026-11-21", Seconds: 900}}
	if !reflect.DeepEqual(s.Activity, want) {
		t.Fatalf("activity = %+v, want %+v", s.Activity, want)
	}
}

func TestNoRepliesIsNoActivity(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"), userLine("2026-11-21T10:00:00Z", "hello"))
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Activity) != 0 {
		t.Fatalf("activity = %+v, want none", s.Activity)
	}
}
