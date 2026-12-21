// SPDX-License-Identifier: Apache-2.0

package channels

// ASSIST-HOSTED c (design 144 D9, catch-up): an always-on assistant is put to
// sleep when idle and woken by the server when its owner writes. The mail
// that woke it arrived while the adapter was stopped, so the watcher must not
// start at UIDNEXT then: it keeps a cursor (UIDVALIDITY + last UID seen) in
// .rysh/channel-state and, on the next start, reads what came after it (at
// most emailCatchUpMax messages). A first start with no cursor still begins
// at UIDNEXT, and a changed UIDVALIDITY drops the cursor.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/channels/fakeplatform"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func catchUpEmailConfig(fake *fakeplatform.Email) msg.ChannelConfig {
	return msg.ChannelConfig{Enabled: true, EmailConfig: &msg.EmailChannelConfig{
		Address: fake.Account, IMAPHost: "127.0.0.1", IMAPPort: 993,
		SMTPHost: "127.0.0.1", SMTPPort: fake.SMTPPort(),
		Username: fake.Account, Password: "synthetic-password",
	}}
}

// startCatchUpEmail starts an adapter on the fake and waits until it watches the INBOX.
func startCatchUpEmail(t *testing.T, fake *fakeplatform.Email) *EmailAdapter {
	t.Helper()
	e := NewEmailAdapterWithDialerForTest(catchUpEmailConfig(fake), fake.Dial)
	if err := e.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !fake.WaitIdle(5 * time.Second) {
		t.Fatal("adapter never watched the fake INBOX")
	}
	return e
}

// subjects collects inbound subjects until none arrives for quiet.
func subjects(e *EmailAdapter, quiet time.Duration) []string {
	var got []string
	for {
		select {
		case m := <-e.InboundCh():
			got = append(got, m.Metadata["subject"])
		case <-time.After(quiet):
			return got
		}
	}
}

func stopEmail(t *testing.T, e *EmailAdapter, fake *fakeplatform.Email) {
	t.Helper()
	if err := e.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !fake.WaitNoSession(5 * time.Second) {
		t.Fatal("the stopped adapter kept an IMAP session")
	}
}

func TestEmailCatchesUpMailThatArrivedWhileStopped(t *testing.T) {
	fake := fakeplatform.NewEmail("assistant@rysh-e2e.invalid")
	defer fake.Close()
	t.Chdir(t.TempDir())
	fake.Deliver("owner@rysh-e2e.invalid", "before-first-start", "old", "")

	a := startCatchUpEmail(t, fake)
	fake.Deliver("owner@rysh-e2e.invalid", "while-running", "hi", "")
	if got := subjects(a, 2*time.Second); strings.Join(got, ",") != "while-running" {
		t.Fatalf("first run got %v, want only the mail that came while it ran (no cursor yet: start at UIDNEXT)", got)
	}
	stopEmail(t, a, fake)

	fake.Deliver("owner@rysh-e2e.invalid", "while-asleep", "wake up", "")
	b := startCatchUpEmail(t, fake)
	defer b.Stop()
	if got := subjects(b, 2*time.Second); strings.Join(got, ",") != "while-asleep" {
		t.Fatalf("after the restart got %v, want exactly the mail that arrived while stopped", got)
	}
}

func TestEmailCatchUpDropsTheCursorWhenUIDValidityChanges(t *testing.T) {
	fake := fakeplatform.NewEmail("assistant@rysh-e2e.invalid")
	defer fake.Close()
	t.Chdir(t.TempDir())
	a := startCatchUpEmail(t, fake)
	stopEmail(t, a, fake)
	fake.Deliver("owner@rysh-e2e.invalid", "while-asleep", "x", "")
	fake.SetUIDValidity(7)
	b := startCatchUpEmail(t, fake)
	defer b.Stop()
	if got := subjects(b, 1500*time.Millisecond); len(got) != 0 {
		t.Fatalf("after a UIDVALIDITY change got %v, want nothing (the saved UID means another mail now)", got)
	}
	// The new validity is the cursor from now on: the next stop and start catch up again.
	stopEmail(t, b, fake)
	fake.Deliver("owner@rysh-e2e.invalid", "after-rebuild", "y", "")
	c := startCatchUpEmail(t, fake)
	defer c.Stop()
	if got := subjects(c, 2*time.Second); strings.Join(got, ",") != "after-rebuild" {
		t.Fatalf("with the new validity saved got %v, want the mail since the last stop", got)
	}
}

func TestEmailCatchUpIsBounded(t *testing.T) {
	fake := fakeplatform.NewEmail("assistant@rysh-e2e.invalid")
	defer fake.Close()
	t.Chdir(t.TempDir())
	a := startCatchUpEmail(t, fake)
	stopEmail(t, a, fake)
	for i := 1; i <= emailCatchUpMax+10; i++ {
		fake.Deliver("owner@rysh-e2e.invalid", fmt.Sprintf("m%03d", i), "x", "")
	}
	b := startCatchUpEmail(t, fake)
	defer b.Stop()
	got := subjects(b, 3*time.Second)
	if len(got) != emailCatchUpMax || got[0] != fmt.Sprintf("m%03d", 11) || got[len(got)-1] != fmt.Sprintf("m%03d", emailCatchUpMax+10) {
		t.Fatalf("catch-up of %d waiting mails gave %d (%v .. %v), want the newest %d in order",
			emailCatchUpMax+10, len(got), catchUpFirst(got), catchUpLast(got), emailCatchUpMax)
	}
}

func catchUpFirst(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func catchUpLast(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[len(s)-1]
}

// security-lead-rysh-code row 16118 (cli): a caught-up mail takes the live
// path, so the same gates hold; the cap skips older mail for good; the cursor
// file is private and holds only numbers.

func TestEmailCatchUpPassesTheSameSenderGate(t *testing.T) {
	fake := fakeplatform.NewEmail("assistant@rysh-e2e.invalid")
	defer fake.Close()
	t.Chdir(t.TempDir())
	cc := catchUpEmailConfig(fake)
	cc.EmailConfig.AuthservID = "mx.rysh-e2e.invalid"
	start := func() *EmailAdapter {
		e := NewEmailAdapterWithDialerForTest(cc, fake.Dial)
		if err := e.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if !fake.WaitIdle(5 * time.Second) {
			t.Fatal("adapter never watched the fake INBOX")
		}
		return e
	}
	pass := []string{"Authentication-Results: mx.rysh-e2e.invalid; dmarc=pass header.from=rysh-e2e.invalid"}
	forged := []string{"Authentication-Results: mx.elsewhere.invalid; dmarc=pass header.from=rysh-e2e.invalid"}
	a := start()
	stopEmail(t, a, fake)
	fake.DeliverMsg(fakeplatform.EmailMsg{From: "owner@rysh-e2e.invalid", Subject: "stamped", Body: "x", Top: pass})
	fake.DeliverMsg(fakeplatform.EmailMsg{From: "owner@rysh-e2e.invalid", Subject: "forged", Body: "x", Top: forged})
	b := start()
	defer b.Stop()
	got := map[string]string{}
	for {
		select {
		case m := <-b.InboundCh():
			got[m.Metadata["subject"]] = m.Metadata["sender_auth"]
			continue
		case <-time.After(2 * time.Second):
		}
		break
	}
	if got["stamped"] != emailSenderAuthPass || got["forged"] != emailSenderAuthFail || len(got) != 2 {
		t.Fatalf("caught-up sender_auth %v, want stamped=pass forged=fail (the live gate)", got)
	}
}

func TestEmailCatchUpKeepsTheReadOnlyGuard(t *testing.T) {
	fake := fakeplatform.NewEmail("assistant@rysh-e2e.invalid")
	defer fake.Close()
	t.Chdir(t.TempDir())
	cc := catchUpEmailConfig(fake)
	cc.EmailConfig.Safety, cc.EmailConfig.SubjectTag = "read_only", "rysh-tag-7Q"
	cc.EmailConfig.AuditLog = t.TempDir() + "/audit.jsonl"
	cc.EmailConfig.AllowFrom = []string{"owner@rysh-e2e.invalid"}
	start := func() *EmailAdapter {
		e := NewEmailAdapterWithDialerForTest(cc, fake.Dial)
		if err := e.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if !fake.WaitIdle(5 * time.Second) {
			t.Fatal("adapter never watched the fake INBOX")
		}
		return e
	}
	a := start()
	stopEmail(t, a, fake)
	fake.Deliver("owner@rysh-e2e.invalid", "[rysh-tag-7Q] tagged", "x", "")
	fake.Deliver("owner@rysh-e2e.invalid", "untagged", "x", "")
	fake.Deliver("stranger@rysh-e2e.invalid", "[rysh-tag-7Q] from a stranger", "x", "")
	b := start()
	defer b.Stop()
	if got := subjects(b, 2*time.Second); strings.Join(got, ",") != "[rysh-tag-7Q] tagged" {
		t.Fatalf("caught-up under the read-only guard: %v, want only the tagged mail from the allow-listed owner", got)
	}
}

func TestEmailCatchUpSkipsOlderMailForGood(t *testing.T) {
	fake := fakeplatform.NewEmail("assistant@rysh-e2e.invalid")
	defer fake.Close()
	t.Chdir(t.TempDir())
	a := startCatchUpEmail(t, fake)
	stopEmail(t, a, fake)
	for i := 1; i <= emailCatchUpMax+5; i++ {
		fake.Deliver("owner@rysh-e2e.invalid", fmt.Sprintf("m%03d", i), "x", "")
	}
	b := startCatchUpEmail(t, fake)
	if got := subjects(b, 3*time.Second); len(got) != emailCatchUpMax {
		t.Fatalf("first catch-up gave %d, want %d", len(got), emailCatchUpMax)
	}
	stopEmail(t, b, fake)
	c := startCatchUpEmail(t, fake)
	defer c.Stop()
	if got := subjects(c, 1500*time.Millisecond); len(got) != 0 {
		t.Fatalf("a second start gave %v: mail over the cap must be skipped, not queued", got)
	}
}

func TestEmailCatchUpCursorIsPrivateAndHoldsNoMessage(t *testing.T) {
	fake := fakeplatform.NewEmail("assistant@rysh-e2e.invalid")
	defer fake.Close()
	t.Chdir(t.TempDir())
	a := startCatchUpEmail(t, fake)
	fake.Deliver("owner@rysh-e2e.invalid", "subject-SECRET-7Q", "body-SECRET-7Q", "")
	subjects(a, 1500*time.Millisecond)
	stopEmail(t, a, fake)
	checkCursorFile(t, ".rysh/channel-state/email-cursor/*.json", "SECRET-7Q", "synthetic-password")
}

// checkCursorFile wants exactly one cursor file, mode 0600, holding none of the given strings.
func checkCursorFile(t *testing.T, glob string, never ...string) {
	t.Helper()
	files, _ := filepath.Glob(glob)
	if len(files) != 1 {
		t.Fatalf("cursor files %v, want exactly one under %s", files, glob)
	}
	info, err := os.Stat(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("cursor file mode %v, want 0600", info.Mode().Perm())
	}
	data, _ := os.ReadFile(files[0])
	for _, s := range never {
		if strings.Contains(string(data), s) {
			t.Fatalf("cursor file holds %q: it keeps positions only", s)
		}
	}
}
