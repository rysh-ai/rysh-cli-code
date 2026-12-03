// SPDX-License-Identifier: Apache-2.0

package review

import (
	"strings"
	"testing"
)

// SC-C2 §5: a merge-blocking todo is a comment with blocking: true; it may
// name no path or line (a whole-change todo). Only resolved clears it.

func todo(body string) Comment {
	return Comment{Body: body, Blocking: true, Author: Author{Kind: "user", Name: "web"}}
}

func TestBlockingTodoNeedsNoPathOrLine(t *testing.T) {
	s := NewStore(newMemKV())
	c, err := s.Add("p1", todo("add the migration test"))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Blocking || c.Path != "" || c.Line != 0 {
		t.Fatalf("stored %+v", c)
	}
	// A line comment that is not blocking still needs its path and line.
	if _, err := s.Add("p1", Comment{Body: "x", Side: "new", Author: Author{Kind: "user", Name: "web"}}); err == nil {
		t.Fatal("a non-blocking comment without a path was stored")
	}
	// A blocking todo on a line is checked like any line comment.
	if _, err := s.Add("p1", Comment{Path: "/etc/passwd", Line: 1, Side: "new", Body: "x", Blocking: true, Author: Author{Kind: "user", Name: "web"}}); err == nil {
		t.Fatal("a blocking todo with a bad path was stored")
	}
	// Half a location is refused: both or neither.
	if _, err := s.Add("p1", Comment{Path: "a.go", Body: "x", Blocking: true, Author: Author{Kind: "user", Name: "web"}}); err == nil {
		t.Fatal("a blocking todo with a path and no line was stored")
	}
}

func TestOpenTodosCountsOpenAndSentNotResolved(t *testing.T) {
	s := NewStore(newMemKV())
	a, _ := s.Add("p1", todo("a"))
	b, _ := s.Add("p1", todo("b"))
	r, _ := s.Add("p1", todo("r"))
	if _, err := s.Add("p1", Comment{Path: "x.go", Line: 1, Side: "new", Body: "not blocking", Author: Author{Kind: "user", Name: "web"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkSent("p1", []string{b.ID}, nowMS()); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState("p1", r.ID, "resolved"); err != nil {
		t.Fatal(err)
	}
	ids, err := s.OpenTodos("p1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != a.ID+","+b.ID {
		t.Fatalf("open todos = %v, want a and b", ids)
	}
	// Reopening a resolved todo blocks again.
	_ = s.SetState("p1", r.ID, "open")
	if ids, _ = s.OpenTodos("p1"); len(ids) != 3 {
		t.Fatalf("after reopen = %v", ids)
	}
}

func TestWholeChangeTodoIsSentAsSuch(t *testing.T) {
	c := todo("add the migration test")
	c.ID = "c1"
	text, in, _ := ComposeFeedback([]Comment{c}, "the web review panel", Base{Ref: "origin/main"}, 32<<10)
	if len(in) != 1 || !strings.Contains(text, "(whole change)") || strings.Contains(text, ":0 (") {
		t.Fatalf("text = %q", text)
	}
}
