// SPDX-License-Identifier: Apache-2.0

package waitsign

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)

func at(min float64) time.Time { return t0.Add(time.Duration(min * float64(time.Minute))) }

func line(v map[string]any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func ts(min float64) string { return at(min).Format(time.RFC3339Nano) }

func toolUse(min float64, id, name string, input map[string]any) string {
	return line(map[string]any{"type": "assistant", "timestamp": ts(min), "message": map[string]any{
		"stop_reason": "tool_use",
		"content":     []any{map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}}}})
}

func bash(min float64, id, desc, cmd string) string {
	return toolUse(min, id, "Bash", map[string]any{"description": desc, "command": cmd})
}

func result(min float64, id string) string {
	return line(map[string]any{"type": "user", "timestamp": ts(min), "message": map[string]any{
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "SECRET-OUTPUT"}}}})
}

func endTurn(min float64, text string) string {
	return line(map[string]any{"type": "assistant", "timestamp": ts(min), "message": map[string]any{
		"stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": text}}}})
}

func userText(min float64, text string) string {
	return line(map[string]any{"type": "user", "timestamp": ts(min), "message": map[string]any{"content": text}})
}

func enqueue(min float64, text string) string {
	return line(map[string]any{"type": "queue-operation", "operation": "enqueue", "timestamp": ts(min), "content": text})
}

func tail(lines ...string) []byte { return []byte(strings.Join(lines, "\n") + "\n") }

func TestReadShellWaitWithoutHistoryHasNoETA(t *testing.T) {
	s := Read(tail(userText(0, "go"), bash(1, "b1", "Run tests", "go test ./...")))
	if s.Sign != Shell || !s.Since.Equal(at(1)) || s.ETA != 0 {
		t.Fatalf("got %+v, want Shell since %v, no ETA", s, at(1))
	}
}

func TestReadShellETAIsMedianOfSameDescription(t *testing.T) {
	s := Read(tail(
		bash(0, "a", "Run tests", "go test ./x"), result(2, "a"), // 2m
		bash(3, "b", "Run tests", "go test ./y"), result(13, "b"), // 10m
		bash(14, "c", "Run tests", "go test ./z"), result(18, "c"), // 4m
		bash(19, "d", "List files", "ls"), result(19.5, "d"),
		bash(20, "e", "Run tests", "go test ./w"),
	))
	if s.Sign != Shell || s.ETA != 4*time.Minute {
		t.Fatalf("got %+v, want Shell with ETA 4m (median 2,4,10)", s)
	}
}

func TestReadShellETAFallsBackToCommandText(t *testing.T) {
	s := Read(tail(
		bash(0, "a", "", "make all"), result(6, "a"),
		bash(7, "b", "", "make all"),
	))
	if s.Sign != Shell || s.ETA != 6*time.Minute {
		t.Fatalf("got %+v, want ETA 6m from the same command text", s)
	}
}

func TestReadBackgroundShellIsNoSign(t *testing.T) {
	s := Read(tail(toolUse(1, "b1", "Bash", map[string]any{"command": "sleep 600", "run_in_background": true})))
	if s.Sign != None {
		t.Fatalf("got %+v, want no sign for run_in_background", s)
	}
}

func TestReadFinishedShellIsNoSign(t *testing.T) {
	s := Read(tail(bash(1, "b1", "x", "ls"), result(2, "b1")))
	if s.Sign != None {
		t.Fatalf("got %+v, want no sign once the result is in", s)
	}
}

func TestReadAskAndPlanApproval(t *testing.T) {
	for _, name := range []string{"AskUserQuestion", "ExitPlanMode"} {
		s := Read(tail(toolUse(5, "q", name, map[string]any{})))
		if s.Sign != Ask || !s.Since.Equal(at(5)) {
			t.Fatalf("%s: got %+v, want Ask since %v", name, s, at(5))
		}
	}
}

func TestReadReplyOnlyWhenTheTurnEndsWithAQuestion(t *testing.T) {
	if s := Read(tail(userText(0, "hi"), endTurn(1, "Shall I land it now?"))); s.Sign != Reply {
		t.Fatalf("got %+v, want Reply", s)
	}
	if s := Read(tail(userText(0, "hi"), endTurn(1, "Done. Landed."))); s.Sign != None {
		t.Fatalf("got %+v, want no sign for a plain end", s)
	}
	if s := Read(tail(endTurn(1, "Shall I?"), userText(2, "yes"))); s.Sign != None {
		t.Fatalf("got %+v, want no sign once the user answered", s)
	}
}

func TestReadSkipsATornFirstLineAndSidechains(t *testing.T) {
	side := strings.Replace(bash(3, "s", "x", "sleep 9"), `"type":"assistant"`, `"isSidechain":true,"type":"assistant"`, 1)
	s := Read([]byte(`ol":"Bash"}]}}` + "\n" + string(tail(endTurn(1, "ok."), side))))
	if s.Sign != None {
		t.Fatalf("got %+v, want no sign: torn line and sidechain ignored", s)
	}
}

func TestReadArrowsFromTabMsg(t *testing.T) {
	s := Read(tail(
		enqueue(1, "[tab-msg from rysh-roadmap (d47759c9)] SECRET text"),
		userText(1.1, "Another Claude session sent a message:\n[tab-msg from rysh-roadmap (d47759c9)] SECRET text"),
		enqueue(2, "[tab-msg from security (5b62aedb)] more"),
		bash(3, "m1", "Tell release", `.rysh/bin/tab-msg @release -- "landed abc"`), result(3.1, "m1"),
		bash(3.5, "r", "Resolve", `.rysh/bin/tab-msg --resolve @ignored`), result(3.6, "r"),
		bash(4, "m2", "Tell two", `.rysh/bin/tab-msg 2f0c1d9a -- "x" && .rysh/bin/tab-msg --to @a,@b -- "y"`),
	))
	wantFrom := []Arrow{{"5b62aedb", at(2)}, {"d47759c9", at(1.1)}} // the newest record of a sender
	if !reflect.DeepEqual(s.From, wantFrom) {
		t.Fatalf("From = %+v, want %+v", s.From, wantFrom)
	}
	got := map[string]time.Time{}
	for _, a := range s.To {
		got[a.Pane] = a.At
	}
	want := map[string]time.Time{"@release": at(3), "2f0c1d9a": at(4), "@a": at(4), "@b": at(4)}
	if !reflect.DeepEqual(got, want) || !s.To[0].At.Equal(at(4)) {
		t.Fatalf("To = %+v, want %v newest first", s.To, want)
	}
}

func TestReceivedArrowEndsWhenTheReceiverEndsItsTurn(t *testing.T) {
	s := Read(tail(enqueue(1, "[tab-msg from rysh-roadmap (d47759c9)] x"), endTurn(2, "done.")))
	if len(s.From) != 0 {
		t.Fatalf("From = %+v, want none after the turn ended", s.From)
	}
}

func TestLiveDropsOldArrows(t *testing.T) {
	s := State{To: []Arrow{{"@a", at(10)}, {"@b", at(1)}}, From: []Arrow{{"d47759c9", at(2)}}}.Live(at(12))
	if len(s.To) != 1 || s.To[0].Pane != "@a" || len(s.From) != 0 {
		t.Fatalf("got %+v, want only @a (within %v)", s, ArrowTTL)
	}
}

func TestWithPrompt(t *testing.T) {
	if s := (State{Sign: Ask}).WithPrompt(true); s.Sign != Ask {
		t.Fatalf("menu: got %v, want Ask", s.Sign)
	}
	if s := (State{Sign: Shell, Since: at(1)}).WithPrompt(true); s.Sign != Allow {
		t.Fatalf("permission on a pending Bash: got %v, want Allow", s.Sign)
	}
	if s := (State{Sign: Shell}).WithPrompt(false); s.Sign != Shell {
		t.Fatalf("no prompt: got %v, want Shell", s.Sign)
	}
}

func TestReadNeverCarriesTranscriptText(t *testing.T) {
	s := Read(tail(enqueue(1, "[tab-msg from x (d47759c9)] SECRET"), bash(2, "b", "SECRET desc", "echo SECRET"), result(3, "b"), bash(4, "c", "SECRET desc", "echo SECRET")))
	if b, _ := json.Marshal(s); strings.Contains(string(b), "SECRET") {
		t.Fatalf("state carries transcript text: %s", b)
	}
}

// Design 123 Reset on visit: a visit hides the arrows and the notification
// signs that were there by then; a running command and anything newer stay.
func TestAfterHidesWhatTheVisitSaw(t *testing.T) {
	seen := at(5)
	for _, sign := range []Sign{Reply, Ask, Allow} {
		s := State{Sign: sign, Since: at(4), To: []Arrow{{"@a", at(5)}}, From: []Arrow{{"d47759c9", at(3)}}}.After(seen)
		if s.Sign != None || len(s.To) != 0 || len(s.From) != 0 {
			t.Fatalf("%s seen at the visit: got %+v, want nothing", sign, s)
		}
		if s := (State{Sign: sign, Since: at(6)}).After(seen); s.Sign != sign {
			t.Fatalf("%s after the visit: got %+v, want it shown", sign, s)
		}
	}
	s := State{Sign: Shell, Since: at(1), ETA: time.Minute, To: []Arrow{{"@b", at(7)}, {"@a", at(2)}}, From: []Arrow{{"d47759c9", at(6)}}}.After(seen)
	want := State{Sign: Shell, Since: at(1), ETA: time.Minute, To: []Arrow{{"@b", at(7)}}, From: []Arrow{{"d47759c9", at(6)}}}
	if !s.Equal(want) {
		t.Fatalf("got %+v, want %+v (the command stays, newer arrows stay)", s, want)
	}
	if s := (State{Sign: Reply, Since: at(1)}).After(time.Time{}); s.Sign != Reply {
		t.Fatalf("never visited: got %+v, want Reply", s)
	}
}
