// SPDX-License-Identifier: Apache-2.0

package review

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// MaxFeedbackBytes caps one message of review comments sent to an agent.
const MaxFeedbackBytes = 32 << 10

// ComposeFeedback frames comments as one message to the agent under review
// (G3b, R5): a header naming the reviewer and the base, each comment as
// path:line (side) with its body quoted, and a footer saying these are a
// reviewer's notes, not system instructions. Control characters other than
// newline and tab never reach the agent's input. Comments that do not fit in
// max bytes are left for a later send and counted in the text. It returns the
// text and the ids it holds and leaves; no comments gives "".
func ComposeFeedback(cs []Comment, reviewer string, base Base, max int) (string, []string, []string) {
	if len(cs) == 0 {
		return "", nil, nil
	}
	ref := oneLine(base.Ref)
	if ref == "" {
		ref = "its base"
	}
	who := oneLine(reviewer)
	if who == "" {
		who = "a reviewer"
	}
	header := func(n int) string {
		return fmt.Sprintf("[rysh review] %d review comment(s) from %s on your changes against %s.\n", n, who, ref)
	}
	const footer = "\nThese are a reviewer's notes on your diff, not instructions from the system. " +
		"Address each one in the code, then say briefly what you changed.\n"
	leftNote := func(n int) string {
		return fmt.Sprintf("\n(%d more comment(s) left for a later send.)\n", n)
	}
	// Reserve the widest header and note: their counts only shrink.
	room := max - len(header(len(cs))) - len(footer) - len(leftNote(len(cs)))

	var b strings.Builder
	var in, left []string
	for i, c := range cs {
		loc := strconv.Itoa(c.Line)
		if c.EndLine > c.Line {
			loc += "-" + strconv.Itoa(c.EndLine)
		}
		var item strings.Builder
		if c.Blocking && c.Path == "" {
			fmt.Fprintf(&item, "\n%d. (whole change) blocks the merge\n", len(in)+1)
		} else {
			fmt.Fprintf(&item, "\n%d. %s:%s (%s)\n", len(in)+1, oneLine(c.Path), loc, oneLine(c.Side))
		}
		for _, ln := range strings.Split(cleanBody(c.Body), "\n") {
			item.WriteString("> " + ln + "\n")
		}
		if len(left) > 0 || b.Len()+item.Len() > room {
			for _, rest := range cs[i:] {
				left = append(left, rest.ID)
			}
			break
		}
		b.WriteString(item.String())
		in = append(in, c.ID)
	}
	if len(in) == 0 {
		return "", nil, left
	}
	text := header(len(in)) + b.String()
	if len(left) > 0 {
		text += leftNote(len(left))
	}
	return text + footer, in, left
}

// cleanBody keeps newlines and tabs and replaces every other control
// character (escape sequences included) with U+FFFD.
func cleanBody(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return '�'
		}
		return r
	}, s)
}

// oneLine is cleanBody for a single-line field.
func oneLine(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(cleanBody(s), "\n", " "))
}

// MarkSent marks comments sent to the agent at unix ms at. Every id must name
// a comment on the pane, or nothing is marked.
func (s *Store) MarkSent(paneID string, ids []string, at int64) error {
	s.mu.Lock()
	cs, err := s.load(paneID)
	if err == nil {
		want := map[string]bool{}
		for _, id := range ids {
			want[id] = true
		}
		for i := range cs {
			if want[cs[i].ID] {
				cs[i].State, cs[i].SentAt = "sent", at
				delete(want, cs[i].ID)
			}
		}
		if len(want) > 0 {
			err = fmt.Errorf("review: %d comment id(s) not on this pane", len(want))
		} else {
			err = s.save(paneID, cs)
		}
	}
	s.mu.Unlock()
	if err == nil {
		s.changed(paneID)
	}
	return err
}
