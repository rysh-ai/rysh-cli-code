// SPDX-License-Identifier: Apache-2.0

package waitsign

import (
	"reflect"
	"testing"
)

// E-115: the watcher re-parsed up to 2 MB of transcript every time a busy
// claude wrote a line (about every second, in every claude pane). A Parser
// is fed only the new bytes, and must say what Read says of the whole.
func TestParserFedInPiecesMatchesRead(t *testing.T) {
	full := tail(
		userText(0, "[tab-msg from rysh-sprinter (edb9f5d3)] go"),
		bash(1, "b1", "Run tests", "go test ./..."), result(3, "b1"),
		bash(4, "b2", "Run tests", "go test ./..."), result(8, "b2"),
		bash(9, "b3", "Tell", ".rysh/bin/tab-msg 5b62aedb-6038-428d-981c-0ab4a3772b48 \"x\""), result(9.1, "b3"),
		enqueue(9.5, "[tab-msg from security-lead (5b62aedb)] ok"),
		bash(10, "b4", "Run tests", "go test ./..."),
	)
	want := Read(full)
	if want.Sign != Shell || want.ETA == 0 || len(want.To) == 0 || len(want.From) == 0 {
		t.Fatalf("fixture: Read = %+v, want an open Shell with an ETA and arrows both ways", want)
	}
	for _, size := range []int{1, 7, 64, 1000, len(full)} {
		p := NewParser()
		for i := 0; i < len(full); i += size {
			j := i + size
			if j > len(full) {
				j = len(full)
			}
			p.Feed(full[i:j])
		}
		if got := p.State(); !reflect.DeepEqual(got, want) {
			t.Errorf("fed in %d-byte pieces: State = %+v, want Read's %+v", size, got, want)
		}
	}
}

// A line is parsed only once it is complete: half a line says nothing yet.
func TestParserWaitsForTheEndOfALine(t *testing.T) {
	ln := bash(1, "b1", "Run tests", "go test ./...")
	p := NewParser()
	p.Feed([]byte(ln[:len(ln)/2]))
	if s := p.State(); s.Sign != None {
		t.Fatalf("after half a line: %+v, want nothing yet", s)
	}
	p.Feed([]byte(ln[len(ln)/2:] + "\n"))
	if s := p.State(); s.Sign != Shell {
		t.Fatalf("after the whole line: %+v, want Shell", s)
	}
}

// An unfinished line is held only up to maxLine; past it the line is dropped
// to its newline, and the lines after it still parse (15394 LOW).
func TestParserDropsAnOverLongLine(t *testing.T) {
	p := NewParser()
	junk := make([]byte, 64<<10)
	for i := range junk {
		junk[i] = 'x'
	}
	for n := 0; n <= maxLine; n += len(junk) {
		p.Feed(junk)
	}
	if len(p.partial) > maxLine {
		t.Fatalf("holding %d bytes of an unfinished line, cap %d", len(p.partial), maxLine)
	}
	p.Feed([]byte("x\n" + bash(1, "b1", "Run tests", "go test ./...") + "\n"))
	if s := p.State(); s.Sign != Shell {
		t.Fatalf("after the over-long line: %+v, want Shell", s)
	}
}
