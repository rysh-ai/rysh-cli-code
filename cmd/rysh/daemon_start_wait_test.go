// SPDX-License-Identifier: Apache-2.0

package main

// The session daemon on a slow host (a nested VM) needs ~24 s to register;
// every start path waited a fixed 10 s, so `rysh create -d` failed while the
// daemon was still coming up (competitor-boat 2026-11-12; boat-image worked
// around it, ad079ba6). waitForSession already returns at once when the
// spawned daemon exits, so only a live, still-starting daemon meets the
// ceiling: it is now one shared, longer timeout, overridable by
// RYSH_DAEMON_START_TIMEOUT, and the wait says once that it is still going.

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/session"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

func TestDaemonStartTimeout(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want time.Duration
	}{
		{"", 60 * time.Second},
		{"90s", 90 * time.Second},
		{"2m", 2 * time.Minute},
		{"not-a-duration", 60 * time.Second},
		{"1s", 10 * time.Second},  // never shorter than the old wait
		{"2h", 10 * time.Minute},  // capped
		{"-5s", 60 * time.Second}, // nonsense: the default
	} {
		t.Setenv("RYSH_DAEMON_START_TIMEOUT", tc.env)
		if got := daemonStartTimeout(); got != tc.want {
			t.Errorf("RYSH_DAEMON_START_TIMEOUT=%q: %s, want %s", tc.env, got, tc.want)
		}
	}
}

// Every start path (create, attach, onboard, assistant, restart, run, script)
// uses the shared timeout: no call passes its own value.
func TestWaitForSessionCallersUseTheSharedTimeout(t *testing.T) {
	wintest.NeedSourceTree(t) // scans this package source
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	call := regexp.MustCompile(`waitForSession\([^)]*\)`)
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range call.FindAllString(string(b), -1) {
			if strings.HasPrefix(c, "waitForSession(store *session.Store") {
				continue // the definition
			}
			n++
			if !strings.Contains(c, "daemonStartTimeout()") {
				t.Errorf("%s: %s does not use daemonStartTimeout()", f, c)
			}
		}
	}
	if n < 8 {
		t.Fatalf("found %d waitForSession calls, want the 8 start paths", n)
	}
}

// A live daemon that registers after the note interval: the wait says once
// that it is still starting, then returns the record.
func TestWaitForSessionSaysOnceItIsStillStarting(t *testing.T) {
	store := newTestStore(t)
	var note bytes.Buffer
	prevW, prevAfter := daemonStartNote, daemonStartNoteAfter
	daemonStartNote, daemonStartNoteAfter = &note, 100*time.Millisecond
	t.Cleanup(func() { daemonStartNote, daemonStartNoteAfter = prevW, prevAfter })

	go func() {
		time.Sleep(400 * time.Millisecond)
		_, _ = store.Upsert(session.Record{Name: "slow", State: "detached", PID: os.Getpid(), NATSPort: 4222})
	}()
	rec, err := waitForSession(store, "slow", 5*time.Second, daemonHandle{exited: make(chan struct{})})
	if err != nil || rec.NATSPort != 4222 {
		t.Fatalf("waitForSession: %v (%+v)", err, rec)
	}
	if got := strings.Count(note.String(), "still starting"); got != 1 {
		t.Fatalf("still-starting note printed %d times, want once: %q", got, note.String())
	}
	if !strings.Contains(note.String(), "RYSH_DAEMON_START_TIMEOUT") {
		t.Errorf("the note should name the override: %q", note.String())
	}
}
