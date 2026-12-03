// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/actors"
)

// O1 (0.2.19): `rysh wait --capture` blocks until a --capture run writes its
// done-sentinel, woken by the file's own events — never a poll. These tests use
// the real filesystem watcher on a temp dir; no daemon, no pane.

const sentinel = "__rysh_capture_done:"

// countReads wraps the capture read so a test can see how often the wait
// looked at the file. A poll would look again and again; an event wait looks
// once, then once per change.
func countReads(t *testing.T) *int {
	t.Helper()
	n := 0
	orig := captureReadFile
	captureReadFile = func(path string) (actors.CaptureFile, error) {
		n++
		return orig(path)
	}
	t.Cleanup(func() { captureReadFile = orig })
	return &n
}

func writeCapture(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendTo(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Error(err)
		return
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Error(err)
	}
}

func TestCaptureWaitWakesOnSentinel(t *testing.T) {
	reads := countReads(t)
	path := writeCapture(t, t.TempDir(), "p1.out", "partial\n")
	go func() {
		time.Sleep(150 * time.Millisecond)
		appendTo(t, path, "more\n")
		time.Sleep(50 * time.Millisecond)
		appendTo(t, path, sentinel+"0\n")
	}()
	start := time.Now()
	o, err := captureWait(path, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != "done" || o.ExitCode != runExitDone || o.ExitStatus != 0 || o.Body != "partial\nmore\n" {
		t.Errorf("outcome = %+v", o)
	}
	if el := time.Since(start); el < 150*time.Millisecond || el > 5*time.Second {
		t.Errorf("returned after %s; want right after the sentinel (~200ms)", el)
	}
	if *reads > 6 {
		t.Errorf("%d reads for 2 writes: that is a poll, not an event wait", *reads)
	}
}

func TestCaptureWaitNeverPolls(t *testing.T) {
	reads := countReads(t)
	path := writeCapture(t, t.TempDir(), "p2.out", "still going\n")
	o, err := captureWait(path, 400*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != "timeout" || o.ExitCode != runExitTimeout || o.Body != "still going\n" {
		t.Errorf("outcome = %+v", o)
	}
	if *reads != 1 {
		t.Errorf("the file was read %d times with no change to it; want 1 (no polling)", *reads)
	}
}

func TestCaptureWaitAlreadyDoneAndFailedRun(t *testing.T) {
	reads := countReads(t)
	path := writeCapture(t, t.TempDir(), "p3.out", "boom\n"+sentinel+"2\n")
	o, err := captureWait(path, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// The run failed: the wait reached its end, and says the run failed.
	if o.Status != "done" || o.ExitStatus != 2 || o.ExitCode != runExitError || *reads != 1 {
		t.Errorf("outcome = %+v, reads %d", o, *reads)
	}
}

func TestCaptureWaitFileReplacedByNewRun(t *testing.T) {
	dir := t.TempDir()
	path := writeCapture(t, dir, "p4.out", "")
	go func() {
		time.Sleep(100 * time.Millisecond)
		// A new --capture run truncates the file with `>`; an editor-style
		// writer replaces it by rename. Both must still wake the wait.
		tmp := writeCapture(t, dir, "p4.tmp", "second run\n"+sentinel+"0\n")
		if err := os.Rename(tmp, path); err != nil {
			t.Error(err)
		}
	}()
	o, err := captureWait(path, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != "done" || o.Body != "second run\n" {
		t.Errorf("outcome = %+v", o)
	}
}

// G10 (run aba419a8): on Windows a file renamed into place is held for a
// moment, and the read after the change failed with a sharing violation. The
// wait reads it again until it is free; a file that stays held is an error.
func TestCaptureWaitRetriesAHeldFile(t *testing.T) {
	held := errors.New("held by another process")
	origBusy, origRead := captureFileBusy, captureReadFile
	t.Cleanup(func() { captureFileBusy, captureReadFile = origBusy, origRead })
	captureFileBusy = func(err error) bool { return errors.Is(err, held) }

	path := writeCapture(t, t.TempDir(), "p5.out", "ok\n"+sentinel+"0\n")
	refusals := 2
	captureReadFile = func(p string) (actors.CaptureFile, error) {
		if refusals > 0 {
			refusals--
			return actors.CaptureFile{}, held
		}
		return origRead(p)
	}
	o, err := captureWait(path, 10*time.Second)
	if err != nil {
		t.Fatalf("a file held for two reads must still be read: %v", err)
	}
	if o.Status != "done" || o.Body != "ok\n" {
		t.Errorf("outcome = %+v", o)
	}

	captureReadFile = func(string) (actors.CaptureFile, error) { return actors.CaptureFile{}, held }
	if _, err := captureWait(path, 10*time.Second); !errors.Is(err, held) {
		t.Errorf("a file that stays held: err = %v, want the held error", err)
	}
}

func TestCaptureWaitMissingFile(t *testing.T) {
	if _, err := captureWait(filepath.Join(t.TempDir(), "nope.out"), time.Second); err == nil {
		t.Error("a capture file that does not exist must be an error, not a wait for ever")
	}
}

func TestParseWaitArgsCapture(t *testing.T) {
	o, err := parseWaitArgs([]string{"wait", "--capture", "abc", "--dir", "/p", "--json"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Capture != "abc" || o.Dir != "/p" || !o.JSON || o.Timeout != waitCaptureDefaultTimeout {
		t.Errorf("opts = %+v", o)
	}
	o, err = parseWaitArgs([]string{"wait", "--capture", "abc", "--timeout", "3h"})
	if err != nil || o.Timeout != 3*time.Hour {
		t.Errorf("--timeout: %+v, %v", o, err)
	}
	for _, bad := range [][]string{
		{"wait", "--capture", "abc", "--pane-id", "p"},
		{"wait", "--capture", "abc", "--until", "idle"},
		{"wait", "--capture", "abc", "--interval", "1s"},
		{"wait", "--dir", "/p", "--pane-id", "p", "--until", "idle"},
	} {
		if _, err := parseWaitArgs(bad); err == nil {
			t.Errorf("parseWaitArgs(%q) = nil error", bad)
		}
	}
}

func TestResolveCaptureArg(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, ".rysh", "captures")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	want := writeCapture(t, dir, "0b9c-pane.out", "x\n")
	if got, err := resolveCaptureArg("0b9c", base); err != nil || got != want {
		t.Errorf("by pane prefix: %q, %v", got, err)
	}
	if got, err := resolveCaptureArg(want, "/elsewhere"); err != nil || got != want {
		t.Errorf("by path: %q, %v", got, err)
	}
	if _, err := resolveCaptureArg("ffff", base); err == nil {
		t.Error("an unknown pane must be an error")
	}
}

func TestCaptureWaitText(t *testing.T) {
	o := captureWaitOutcome{Status: "done", ExitCode: runExitError, ExitStatus: 2, Path: "/p/x.out", Body: "boom"}
	got := captureWaitText(o)
	for _, want := range []string{"exit 2", "/p/x.out", "boom\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("text lacks %q:\n%s", want, got)
		}
	}
}
