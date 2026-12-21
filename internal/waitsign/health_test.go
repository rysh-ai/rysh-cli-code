// SPDX-License-Identifier: Apache-2.0

package waitsign

import (
	"regexp"
	"strings"
	"testing"
)

// AGENT-HEALTH: a turn opens with the person's message and closes at end_turn;
// LastAt follows the last line.
func TestParserHealthTurnOpenAndLastAt(t *testing.T) {
	p := NewParser()
	p.Feed(tail(userText(0, "go")))
	if h := p.Health(); !h.TurnOpen || !h.LastAt.Equal(at(0)) {
		t.Fatalf("after the message: %+v, want an open turn at %v", h, at(0))
	}
	p.Feed(tail(bash(1, "b1", "Run tests", "go test ./..."), result(2, "b1")))
	if h := p.Health(); !h.TurnOpen || !h.LastAt.Equal(at(2)) {
		t.Fatalf("after a tool call: %+v, want an open turn at %v", h, at(2))
	}
	p.Feed(tail(endTurn(3, "done")))
	if h := p.Health(); h.TurnOpen || !h.LastAt.Equal(at(3)) {
		t.Fatalf("after end_turn: %+v, want a closed turn at %v", h, at(3))
	}
}

// The same call hashes the same, another call differently; only hashes, only
// the last HealthCalls, and a new turn starts over.
func TestParserHealthCallsAreHashesOfThisTurn(t *testing.T) {
	p := NewParser()
	lines := []string{userText(0, "go")}
	for i := 0; i < 3; i++ {
		id := "s" + string(rune('a'+i))
		lines = append(lines, bash(float64(1+i), id, "Run tests", "go test ./... SECRET-CMD"), result(float64(1+i)+0.5, id))
	}
	lines = append(lines, toolUse(5, "r1", "Read", map[string]any{"file_path": "/x/SECRET-PATH"}))
	p.Feed(tail(lines...))
	h := p.Health()
	if len(h.Calls) != 4 || h.Calls[0] != h.Calls[1] || h.Calls[1] != h.Calls[2] || h.Calls[3] == h.Calls[2] {
		t.Fatalf("Calls = %q, want 3 equal then 1 other", h.Calls)
	}
	hexRE := regexp.MustCompile(`^[0-9a-f]{16}$`)
	for _, c := range h.Calls {
		if !hexRE.MatchString(c) || strings.Contains(c, "SECRET") {
			t.Errorf("call %q is not a 16-hex hash", c)
		}
	}
	more := []string{}
	for i := 0; i < HealthCalls+4; i++ {
		id := "m" + string(rune('a'+i))
		more = append(more, toolUse(float64(6+i), id, "Read", map[string]any{"file_path": id}))
	}
	p.Feed(tail(more...))
	if n := len(p.Health().Calls); n != HealthCalls {
		t.Errorf("kept %d calls, want %d", n, HealthCalls)
	}
	p.Feed(tail(endTurn(30, "done"), userText(31, "next")))
	if h := p.Health(); !h.TurnOpen || len(h.Calls) != 0 {
		t.Errorf("a new turn: %+v, want open with no calls", h)
	}
}
