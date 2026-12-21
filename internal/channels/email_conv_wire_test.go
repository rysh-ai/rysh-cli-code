// SPDX-License-Identifier: Apache-2.0

package channels

// EM-CONV step 2: W1 an inbound mail's headers become a thread message (the
// sender lower-cased, References in order, the Date parsed); W2 a mail with no
// Message-ID is not filed; W3 one thread store per directory in a process;
// W4 a humanoid's draft directory is under email/drafts/<name> and a name
// that is not one path element gets none.

import (
	"path/filepath"
	"testing"
	"time"
)

func TestInboundMailBecomesAThreadMessage(t *testing.T) {
	m, ok := EmailThreadMessageFromInbound("Bob@Example.COM", map[string]string{
		"message_id":  " <m2@x> ",
		"in_reply_to": "<m1@x>",
		"references":  "<m0@x> <m1@x>",
		"from_email":  "Bob@Example.COM",
		"subject":     "Re: plan",
		"date":        "Mon, 07 Dec 2026 10:00:00 +0000",
	})
	if !ok {
		t.Fatal("a mail with a Message-ID was not turned into a thread message")
	}
	want := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if m.MessageID != "<m2@x>" || m.InReplyTo != "<m1@x>" || m.From != "bob@example.com" || m.Subject != "Re: plan" || !m.Date.Equal(want) {
		t.Errorf("thread message = %+v", m)
	}
	if len(m.References) != 2 || m.References[0] != "<m0@x>" || m.References[1] != "<m1@x>" {
		t.Errorf("references = %v, want [<m0@x> <m1@x>]", m.References)
	}
}

func TestInboundMailWithoutMessageIDIsNotFiled(t *testing.T) {
	if _, ok := EmailThreadMessageFromInbound("a@x", map[string]string{"subject": "hi"}); ok {
		t.Fatal("a mail with no Message-ID was turned into a thread message")
	}
}

func TestSharedThreadStoreIsOnePerDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "threads")
	a, err := SharedEmailThreads(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := SharedEmailThreads(dir + string(filepath.Separator))
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("two opens of one directory gave two stores; a reader could miss the writer's threads")
	}
	if _, err := a.Add(EmailThreadMessage{MessageID: "<m@x>", From: "a@x"}); err != nil {
		t.Fatal(err)
	}
	if len(b.Threads("a@x")) != 1 {
		t.Fatal("the second handle does not see the first one's thread")
	}
}

func TestDraftsDirIsPerHumanoid(t *testing.T) {
	got, ok := EmailDraftsDir("/w/.rysh", "mail-bot")
	if !ok || got != filepath.Join("/w/.rysh", "email", "drafts", "mail-bot") {
		t.Fatalf("drafts dir = %q, %v", got, ok)
	}
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`} {
		if d, ok := EmailDraftsDir("/w/.rysh", bad); ok {
			t.Errorf("name %q got drafts dir %q", bad, d)
		}
	}
}
