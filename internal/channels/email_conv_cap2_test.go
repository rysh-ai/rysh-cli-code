// SPDX-License-Identifier: Apache-2.0

package channels

// LOW-5 review (security-lead 16295): LOW5-A a save that does not fit after
// every drop must leave the store as it was, in memory and on disk; LOW5-B
// the drop order follows filing order, not the sender-set Date header, so a
// future-dated thread does not outlive real ones.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestThreadStoreRefusedJoinLeavesStoreAsItWas(t *testing.T) {
	lowThreadCap(t, 8192)
	dir := t.TempDir()
	s, err := OpenEmailThreadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Add(EmailThreadMessage{MessageID: "<other@x>", From: "o@example.com", Subject: "other"})
	if err != nil {
		t.Fatal(err)
	}
	long, err := s.Add(EmailThreadMessage{MessageID: "<long@x>", From: "c@example.com", Subject: strings.Repeat("s", 3000)})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, threadsFile))
	if err != nil {
		t.Fatal(err)
	}
	// The cap drops under the long thread's own subject: a short reply fits by
	// itself, but its thread cannot fit whatever is dropped.
	emailThreadsMaxBytes = 2000
	if _, err := s.Add(EmailThreadMessage{MessageID: "<reply@x>", InReplyTo: "<long@x>", From: "c@example.com", Subject: "re"}); err == nil {
		t.Fatal("a reply whose thread cannot fit under the cap was filed without an error")
	}
	after, err := os.ReadFile(filepath.Join(dir, threadsFile))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Error("a refused save changed threads.json")
	}
	if _, ok := s.Thread(other); !ok {
		t.Error("a refused save dropped another thread from memory")
	}
	th, ok := s.Thread(long)
	if !ok || len(th.Messages) != 1 || th.Messages[0].MessageID != "<long@x>" {
		t.Errorf("a refused save changed the long thread in memory: %+v", th.Messages)
	}
	emailThreadsMaxBytes = 8192
	id, err := s.Add(EmailThreadMessage{MessageID: "<reply@x>", InReplyTo: "<long@x>", From: "c@example.com", Subject: "re"})
	if err != nil || id != long {
		t.Errorf("the refused reply was remembered as filed: id %q err %v, want filed into %q", id, err, long)
	}
	if th, _ := s.Thread(long); len(th.Messages) != 2 {
		t.Errorf("long thread has %d messages after the reply is filed, want 2", len(th.Messages))
	}
}

func TestThreadStoreDropsByFilingOrderNotHeaderDate(t *testing.T) {
	lowThreadCap(t, 4096)
	dir := t.TempDir()
	s, err := OpenEmailThreadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	future, err := s.Add(EmailThreadMessage{MessageID: "<future@x>", From: "f@example.com",
		Subject: "dated 2099", Date: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var last string
	for i := 0; i < 200; i++ {
		last, err = s.Add(EmailThreadMessage{MessageID: fmt.Sprintf("<n%03d@x>", i), From: fmt.Sprintf("c%03d@example.com", i),
			Subject: "order " + strings.Repeat("x", 60), Date: t0.Add(time.Duration(i) * time.Minute)})
		if err != nil {
			t.Fatalf("Add %d: %v", i, err)
		}
	}
	if _, ok := s.Thread(future); ok {
		t.Error("a future-dated thread filed first outlived 200 later threads")
	}
	if _, ok := s.Thread(last); !ok {
		t.Error("the last filed thread was dropped")
	}
	s2, err := OpenEmailThreadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Add(EmailThreadMessage{MessageID: "<after-reopen@x>", From: "z@example.com", Subject: "z"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s2.Thread(last); !ok {
		t.Error("after a reopen the newest filed thread was dropped first: filing order did not survive the restart")
	}
}
