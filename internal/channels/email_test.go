// SPDX-License-Identifier: Apache-2.0

package channels

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// EM-CONV a: a reply joins its thread by In-Reply-To, or by References when
// its direct parent was never filed; threads are per customer address and
// survive a restart; only headers are stored.
func TestReplyJoinsThreadByInReplyTo(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "threads")
	s, err := OpenEmailThreadStore(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t0 := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	add := func(m EmailThreadMessage) string {
		t.Helper()
		id, err := s.Add(m)
		if err != nil || id == "" {
			t.Fatalf("add %s: %q %v", m.MessageID, id, err)
		}
		return id
	}
	root := add(EmailThreadMessage{MessageID: "<a@x>", From: "carol@x.io", Subject: "plan", Date: t0})
	reply := add(EmailThreadMessage{MessageID: "<b@x>", InReplyTo: "<a@x>", References: []string{"<a@x>"},
		From: "carol@x.io", Subject: "Re: plan", Date: t0.Add(time.Hour)})
	if reply != root {
		t.Fatalf("reply filed in %s, want thread %s (In-Reply-To)", reply, root)
	}
	// Parent <c@x> was never fetched; References still names <b@x>.
	late := add(EmailThreadMessage{MessageID: "<d@x>", InReplyTo: "<c@x>", References: []string{"<a@x>", "<b@x>", "<c@x>"},
		From: "carol@x.io", Subject: "Re: plan", Date: t0.Add(3 * time.Hour)})
	if late != root {
		t.Errorf("reply with an unknown parent filed in %s, want %s (References)", late, root)
	}
	other := add(EmailThreadMessage{MessageID: "<z@y>", From: "dave@y.io", Subject: "hello", Date: t0})
	if other == root {
		t.Errorf("an unrelated mail joined thread %s", root)
	}
	if again := add(EmailThreadMessage{MessageID: "<b@x>", InReplyTo: "<a@x>", From: "carol@x.io", Date: t0.Add(time.Hour)}); again != root {
		t.Errorf("a re-fetched message filed in %s", again)
	}

	s2, err := OpenEmailThreadStore(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	ths := s2.Threads("carol@x.io")
	if len(ths) != 1 || ths[0].ID != root || len(ths[0].Messages) != 3 || ths[0].Subject != "plan" {
		t.Fatalf("carol threads after restart = %+v, want one thread of 3", ths)
	}
	if th, ok := s2.Thread(other); !ok || th.Customer != "dave@y.io" {
		t.Errorf("dave thread = %+v %v", th, ok)
	}
	// Headers only, owner-only file mode.
	ents, _ := os.ReadDir(dir)
	if len(ents) == 0 {
		t.Fatalf("no file in %s", dir)
	}
	for _, e := range ents {
		fi, _ := e.Info()
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", e.Name(), fi.Mode().Perm())
		}
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		if strings.Contains(string(b), "Body") {
			t.Errorf("%s stores a body field", e.Name())
		}
	}
}
