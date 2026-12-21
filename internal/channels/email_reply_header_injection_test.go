// SPDX-License-Identifier: Apache-2.0

package channels

// MED-1 (security-lead-rysh-code row 16116, 2026-12-07): a reply's Subject comes
// from the thread's tracked inbound subject, which decodeHeader may have turned
// into CR/LF (an RFC 2047 encoded-word), and its In-Reply-To/References from the
// inbound Message-Id, raw. Either one could add a header (Bcc, Reply-To) or body
// text to a mail the rysh mailbox sends. A reply keeps one Subject line, capped,
// and threads only on a well-formed message id.

import (
	"bufio"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

func replyHeaders(t *testing.T, e *EmailAdapter, thread string) (textproto.MIMEHeader, string) {
	t.Helper()
	msg, _ := e.composeReply(OutboundMessage{RecipientID: "owner@rysh-e2e.invalid", ThreadID: thread, Content: "the answer"}, "box@rysh-e2e.invalid", time.Unix(0, 0))
	r := textproto.NewReader(bufio.NewReader(strings.NewReader(msg)))
	h, err := r.ReadMIMEHeader()
	if err != nil {
		t.Fatalf("reply headers do not parse: %v\n%q", err, msg)
	}
	rest, _ := r.R.ReadString(0)
	return h, rest
}

func noInjectedHeaders(t *testing.T, h textproto.MIMEHeader, body, what string) {
	t.Helper()
	for k := range h {
		switch k {
		case "From", "To", "Subject", "In-Reply-To", "References", "Mime-Version", "Content-Type", "Date", "Message-Id":
		default:
			t.Errorf("%s: extra header %q = %q", what, k, h[k])
		}
	}
	if body != "the answer" {
		t.Errorf("%s: body = %q, want %q", what, body, "the answer")
	}
}

func TestReplySubjectFromEncodedWordCRLFAddsNoHeader(t *testing.T) {
	thread := "<a1@mail.gmail.com>"
	subj := decodeHeader("=?utf-8?q?rysh-assist-test_ping=0D=0ABcc:_evil@x.invalid=0D=0A=0D=0Ainjected?=")
	if !strings.Contains(subj, "\r\n") {
		t.Fatalf("fixture: decodeHeader kept no CR/LF: %q", subj)
	}
	e := &EmailAdapter{lastSubjects: map[string]string{thread: subj}}
	h, body := replyHeaders(t, e, thread)
	noInjectedHeaders(t, h, body, "encoded-word CRLF subject")
	if got := h.Get("Subject"); !strings.HasPrefix(got, "Re: rysh-assist-test ping") {
		t.Errorf("Subject = %q, want it to keep the tagged subject on one line", got)
	}
	if got := h.Get("In-Reply-To"); got != thread {
		t.Errorf("In-Reply-To = %q, want %q", got, thread)
	}
}

func TestReplyThreadIDWithCRLFDropsThreadingHeaders(t *testing.T) {
	thread := "<a2@mail.gmail.com>\r\nBcc: evil@x.invalid"
	e := &EmailAdapter{lastSubjects: map[string]string{thread: "rysh-assist-test ping"}}
	h, body := replyHeaders(t, e, thread)
	noInjectedHeaders(t, h, body, "CRLF Message-Id")
	if h.Get("In-Reply-To") != "" || h.Get("References") != "" {
		t.Errorf("threading headers kept for a malformed id: In-Reply-To %q References %q", h.Get("In-Reply-To"), h.Get("References"))
	}
}

func TestReplySubjectIsCapped(t *testing.T) {
	thread := "<a3@mail.gmail.com>"
	e := &EmailAdapter{lastSubjects: map[string]string{thread: "rysh-assist-test " + strings.Repeat("x", 2000)}}
	h, _ := replyHeaders(t, e, thread)
	if n := len(h.Get("Subject")); n > 250 {
		t.Errorf("Subject is %d bytes, want <= 250", n)
	}
}

func TestReplyWellFormedThreadKeepsSubjectAndThreading(t *testing.T) {
	thread := "<CA+HT29q=x@mail.gmail.com>"
	e := &EmailAdapter{lastSubjects: map[string]string{thread: "rysh-assist-test ping"}}
	h, body := replyHeaders(t, e, thread)
	noInjectedHeaders(t, h, body, "well-formed")
	if h.Get("Subject") != "Re: rysh-assist-test ping" || h.Get("In-Reply-To") != thread || h.Get("References") != thread {
		t.Errorf("headers = Subject %q In-Reply-To %q References %q", h.Get("Subject"), h.Get("In-Reply-To"), h.Get("References"))
	}
}
