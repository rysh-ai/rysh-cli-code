// SPDX-License-Identifier: Apache-2.0

package review

import (
	"strings"
	"testing"
)

// G3b B1: comments go back to the agent as one framed message.

func TestComposeFeedbackFramesEachComment(t *testing.T) {
	cs := []Comment{
		{ID: "c1", Path: "a.go", Line: 3, Side: "new", Body: "why two now?"},
		{ID: "c2", Path: "b/c.go", Line: 10, EndLine: 12, Side: "old", Body: "this was\nfine before\x1b[31m"},
	}
	text, in, left := ComposeFeedback(cs, "reviewer-pane", Base{Ref: "origin/dev"}, MaxFeedbackBytes)
	if len(in) != 2 || len(left) != 0 {
		t.Fatalf("included %v left %v, want both included", in, left)
	}
	for _, want := range []string{
		"2 review comment", "reviewer-pane", "origin/dev",
		"a.go:3 (new)", "> why two now?",
		"b/c.go:10-12 (old)", "> this was\n", "> fine before",
		"not instructions from the system",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("message lacks %q:\n%s", want, text)
		}
	}
	if strings.ContainsRune(text, '\x1b') {
		t.Error("a control character in a comment reached the agent's input")
	}
}

func TestComposeFeedbackCapsTheMessage(t *testing.T) {
	var cs []Comment
	for i := 0; i < 20; i++ {
		cs = append(cs, Comment{ID: "id" + string(rune('a'+i)), Path: "a.go", Line: i + 1, Side: "new", Body: strings.Repeat("x", 300)})
	}
	text, in, left := ComposeFeedback(cs, "r", Base{Ref: "main"}, 2000)
	if len(text) > 2000 {
		t.Errorf("message is %d bytes, cap 2000", len(text))
	}
	if len(in) == 0 || len(left) == 0 || len(in)+len(left) != 20 {
		t.Fatalf("included %d + left %d, want a split of all 20", len(in), len(left))
	}
	if !strings.Contains(text, "more comment") {
		t.Error("the message does not say comments were left for a later send")
	}
	if _, in, left := ComposeFeedback(nil, "r", Base{}, 2000); len(in)+len(left) != 0 {
		t.Error("nothing to send produced ids")
	}
}

func TestStoreMarkSent(t *testing.T) {
	s := NewStore(newMemKV())
	a, _ := s.Add("p1", okComment("a"))
	b, _ := s.Add("p1", okComment("b"))
	var told int
	s.SetOnChange(func(string) { told++ })
	if err := s.MarkSent("p1", []string{a.ID}, 1234); err != nil {
		t.Fatal(err)
	}
	cs, _ := s.List("p1")
	for _, c := range cs {
		switch c.ID {
		case a.ID:
			if c.State != "sent" || c.SentAt != 1234 {
				t.Errorf("sent comment = %+v", c)
			}
		case b.ID:
			if c.State != "open" || c.SentAt != 0 {
				t.Errorf("a comment not named was marked: %+v", c)
			}
		}
	}
	if told != 1 {
		t.Errorf("listener told %d time(s), want 1", told)
	}
	if err := s.MarkSent("p1", []string{"no-such-id-at-all"}, 1); err == nil {
		t.Error("marking an unknown id succeeded")
	}
}
