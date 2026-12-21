// SPDX-License-Identifier: Apache-2.0

package channels

// LOW-2 (security-lead-rysh-code row 16116 addendum, 2026-12-07): SendEmail is
// the tool and compose path, and a model steered by inbound mail can choose its
// subject, recipient, reply-to id and attachment names. None of them may add a
// header or a MIME part: header values stay on one line, the subject is capped,
// and In-Reply-To/References need a well-formed message id (as composeReply).

import (
	"bufio"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

const lowTwoBcc = "\r\nBcc: evil@x.invalid"

func noInjectedLine(t *testing.T, msg, what string) textproto.MIMEHeader {
	t.Helper()
	for _, l := range strings.Split(strings.ReplaceAll(msg, "\r", ""), "\n") {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), "bcc:") {
			t.Errorf("%s: injected line %q", what, l)
		}
	}
	h, err := textproto.NewReader(bufio.NewReader(strings.NewReader(msg))).ReadMIMEHeader()
	if err != nil {
		t.Fatalf("%s: headers do not parse: %v", what, err)
	}
	for k := range h {
		switch k {
		case "From", "To", "Subject", "In-Reply-To", "References", "Mime-Version", "Content-Type", "Date", "Message-Id":
		default:
			t.Errorf("%s: extra header %q = %q", what, k, h[k])
		}
	}
	return h
}

func TestSendEmailSubjectWithCRLFAddsNoHeader(t *testing.T) {
	msg := composeEmail("box@rysh-e2e.invalid", "owner@rysh-e2e.invalid", "rysh-assist-test hi"+lowTwoBcc, "the body", "", nil, time.Unix(0, 0))
	h := noInjectedLine(t, msg, "CRLF subject")
	if !strings.HasPrefix(h.Get("Subject"), "rysh-assist-test hi") {
		t.Errorf("Subject = %q", h.Get("Subject"))
	}
	if !strings.HasSuffix(msg, "\r\n\r\nthe body") {
		t.Errorf("body moved: %q", msg)
	}
}

func TestSendEmailRecipientWithCRLFAddsNoHeader(t *testing.T) {
	noInjectedLine(t, composeEmail("box@rysh-e2e.invalid", "owner@rysh-e2e.invalid"+lowTwoBcc, "s", "b", "", nil, time.Unix(0, 0)), "CRLF recipient")
}

func TestSendEmailInReplyToWithCRLFDropsThreading(t *testing.T) {
	h := noInjectedLine(t, composeEmail("box@rysh-e2e.invalid", "owner@rysh-e2e.invalid", "s", "b", "<a@x.invalid>"+lowTwoBcc, nil, time.Unix(0, 0)), "CRLF in-reply-to")
	if h.Get("In-Reply-To") != "" || h.Get("References") != "" {
		t.Errorf("threading kept for a malformed id: %q / %q", h.Get("In-Reply-To"), h.Get("References"))
	}
}

func TestSendEmailAttachmentNameWithCRLFAddsNoPartHeader(t *testing.T) {
	att := []Attachment{{Filename: "a.txt" + lowTwoBcc, ContentType: "text/plain", Data: []byte("x")}}
	noInjectedLine(t, composeEmail("box@rysh-e2e.invalid", "owner@rysh-e2e.invalid", "s", "b", "", att, time.Unix(0, 0)), "CRLF attachment name")
}

func TestSendEmailSubjectIsCapped(t *testing.T) {
	h := noInjectedLine(t, composeEmail("box@rysh-e2e.invalid", "owner@rysh-e2e.invalid", strings.Repeat("x", 2000), "b", "", nil, time.Unix(0, 0)), "long subject")
	if n := len(h.Get("Subject")); n > 250 {
		t.Errorf("Subject is %d bytes, want <= 250", n)
	}
}

func TestSendEmailWellFormedKeepsHeaders(t *testing.T) {
	h := noInjectedLine(t, composeEmail("box@rysh-e2e.invalid", "owner@rysh-e2e.invalid", "rysh-assist-test hi", "b", "<a@x.invalid>", nil, time.Unix(0, 0)), "well-formed")
	if h.Get("Subject") != "rysh-assist-test hi" || h.Get("To") != "owner@rysh-e2e.invalid" || h.Get("In-Reply-To") != "<a@x.invalid>" {
		t.Errorf("headers = %v", h)
	}
}
