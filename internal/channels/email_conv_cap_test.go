// SPDX-License-Identifier: Apache-2.0

package channels

// LOW-5 (security-lead, 0.2.31): threads.json had no size cap, so once it
// grew past the web reader's EmailStoreMaxBytes the thread view answered 500.
// The store now keeps the file under the cap by dropping the threads whose
// last message is oldest; one message too large to fit is refused.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func lowThreadCap(t *testing.T, n int) {
	t.Helper()
	orig := emailThreadsMaxBytes
	emailThreadsMaxBytes = n
	t.Cleanup(func() { emailThreadsMaxBytes = orig })
}

func threadFileSize(t *testing.T, dir string) int {
	t.Helper()
	fi, err := os.Stat(filepath.Join(dir, threadsFile))
	if err != nil {
		t.Fatal(err)
	}
	return int(fi.Size())
}

func TestThreadStoreStaysUnderTheCap(t *testing.T) {
	lowThreadCap(t, 4096)
	dir := t.TempDir()
	s, err := OpenEmailThreadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var first, last string
	for i := 0; i < 200; i++ {
		id, err := s.Add(EmailThreadMessage{
			MessageID: fmt.Sprintf("<m%03d@x>", i),
			From:      fmt.Sprintf("c%03d@example.com", i),
			Subject:   "order " + strings.Repeat("x", 60),
			Date:      t0.Add(time.Duration(i) * time.Minute),
		})
		if err != nil {
			t.Fatalf("Add %d: %v", i, err)
		}
		if i == 0 {
			first = id
		}
		last = id
		if n := threadFileSize(t, dir); n > 4096 {
			t.Fatalf("after Add %d threads.json is %d bytes, over the 4096 cap", i, n)
		}
	}
	if _, ok := s.Thread(last); !ok {
		t.Error("the newest thread was dropped")
	}
	if _, ok := s.Thread(first); ok {
		t.Error("the oldest thread was kept although the store is over the cap")
	}
	s2, err := OpenEmailThreadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(s2.Threads("")) != len(s.Threads("")) {
		t.Errorf("reopened store has %d threads, memory has %d", len(s2.Threads("")), len(s.Threads("")))
	}
}

func TestThreadStoreCapTrimsOneLongThread(t *testing.T) {
	lowThreadCap(t, 4096)
	dir := t.TempDir()
	s, err := OpenEmailThreadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	prev := ""
	var id string
	for i := 0; i < 200; i++ {
		mid := fmt.Sprintf("<r%03d@x>", i)
		id, err = s.Add(EmailThreadMessage{MessageID: mid, InReplyTo: prev, From: "c@example.com",
			Subject: "re: order " + strings.Repeat("y", 40), Date: t0.Add(time.Duration(i) * time.Minute)})
		if err != nil {
			t.Fatalf("Add %d: %v", i, err)
		}
		prev = mid
	}
	if n := threadFileSize(t, dir); n > 4096 {
		t.Fatalf("threads.json is %d bytes, over the 4096 cap", n)
	}
	th, ok := s.Thread(id)
	if !ok || len(th.Messages) == 0 {
		t.Fatal("the one thread is gone")
	}
	if got := th.Messages[len(th.Messages)-1].MessageID; got != "<r199@x>" {
		t.Errorf("newest message kept = %s, want <r199@x>", got)
	}
	if th.Messages[0].MessageID == "<r000@x>" {
		t.Error("the oldest message was kept although the thread is over the cap")
	}
}

func TestThreadStoreRefusesAMessageOverTheCap(t *testing.T) {
	lowThreadCap(t, 4096)
	dir := t.TempDir()
	s, err := OpenEmailThreadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(EmailThreadMessage{MessageID: "<ok@x>", From: "c@example.com", Subject: "hi"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, threadsFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(EmailThreadMessage{MessageID: "<big@x>", From: "c@example.com", Subject: strings.Repeat("z", 5000)}); err == nil {
		t.Error("a message larger than the cap was filed without an error")
	}
	after, err := os.ReadFile(filepath.Join(dir, threadsFile))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Error("a refused message changed threads.json")
	}
	if len(s.Threads("")) != 1 {
		t.Errorf("store has %d threads after the refused message, want 1", len(s.Threads("")))
	}
}
