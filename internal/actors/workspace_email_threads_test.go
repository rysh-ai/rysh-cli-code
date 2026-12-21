// SPDX-License-Identifier: Apache-2.0

package actors

// EM-CONV step 2: `##email threads [<address>]` lists the workspace's
// conversations newest first, `##email thread <id>` shows one; subjects come
// from outside mail, so they are printed without control characters.

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

func threadsWorkspace(t *testing.T) (*WorkspaceActor, *channels.EmailThreadStore) {
	t.Helper()
	ryshDir := filepath.Join(t.TempDir(), ".rysh")
	st, err := channels.SharedEmailThreads(channels.EmailThreadsDir(ryshDir))
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for _, m := range []channels.EmailThreadMessage{
		{MessageID: "<b1@x>", From: "bob@x.invalid", Subject: "plan \x1b[31mred\x1b[0m", Date: day},
		{MessageID: "<b2@x>", InReplyTo: "<b1@x>", From: "bob@x.invalid", Subject: "Re: plan", Date: day.Add(time.Hour)},
		{MessageID: "<a1@x>", From: "ana@x.invalid", Subject: "invoice", Date: day.Add(2 * time.Hour)},
	} {
		if _, err := st.Add(m); err != nil {
			t.Fatal(err)
		}
	}
	return &WorkspaceActor{cfg: config.Config{RyshDir: ryshDir}}, st
}

func TestEmailThreadsCommandListsConversations(t *testing.T) {
	w, st := threadsWorkspace(t)
	var out strings.Builder
	if err := w.handleEmailCommand(&out, []string{"threads"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	ana, bob := st.Threads("ana@x.invalid")[0], st.Threads("bob@x.invalid")[0]
	if !strings.Contains(got, ana.ID) || !strings.Contains(got, bob.ID) || !strings.Contains(got, "ana@x.invalid") {
		t.Fatalf("##email threads = %q, want both conversations", got)
	}
	if strings.Index(got, ana.ID) > strings.Index(got, bob.ID) {
		t.Errorf("##email threads = %q, want the newest conversation first", got)
	}
	if strings.Contains(got, "\x1b") {
		t.Errorf("##email threads printed a control character from a subject: %q", got)
	}

	out.Reset()
	if err := w.handleEmailCommand(&out, []string{"threads", "BOB@x.invalid"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, bob.ID) || strings.Contains(got, ana.ID) {
		t.Errorf("##email threads bob = %q, want bob's conversation only", got)
	}
}

func TestEmailThreadCommandShowsOneConversation(t *testing.T) {
	w, st := threadsWorkspace(t)
	bob := st.Threads("bob@x.invalid")[0]
	var out strings.Builder
	if err := w.handleEmailCommand(&out, []string{"thread", bob.ID}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "<b1@x>") || !strings.Contains(got, "<b2@x>") || !strings.Contains(got, "Re: plan") {
		t.Fatalf("##email thread = %q, want both messages", got)
	}
	if strings.Contains(got, "\x1b") {
		t.Errorf("##email thread printed a control character: %q", got)
	}
	if err := w.handleEmailCommand(&out, []string{"thread", "t-missing"}); err == nil {
		t.Error("##email thread with an unknown id did not fail")
	}
}
