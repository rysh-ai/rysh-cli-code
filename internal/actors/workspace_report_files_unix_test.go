// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// MORNING-REPORT step 2 r2 (security-lead-rysh-code row 15854): the daemon
// writes the reports dir on a timer, unsandboxed, and a pane can write there.
// A link a pane plants (report, marker or the dir itself) is never written
// through (MED-1, N-1 for the weekly digest), and a FIFO in place of a file it
// reads never hangs the workspace actor (LOW-1).

const plantedText = "the user's own file\n"

// plantTarget is a file outside the reports dir that a planted link points at.
func plantTarget(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "shellrc")
	if err := os.WriteFile(p, []byte(plantedText), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustBeUntouched(t *testing.T, p string) {
	t.Helper()
	if b, err := os.ReadFile(p); err != nil || string(b) != plantedText {
		t.Errorf("the link target was changed: %q, %v", b, err)
	}
}

// mustBeOwnFile: path is now a regular owner-only file, not the planted link.
func mustBeOwnFile(t *testing.T, p string) {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Errorf("%s after the write: %v, %v; want a regular 0600 file", filepath.Base(p), fi, err)
	}
}

func mustBeEmptyDir(t *testing.T, dir string) {
	t.Helper()
	if es, err := os.ReadDir(dir); err != nil || len(es) != 0 {
		t.Errorf("the link target dir got %d entries (%v)", len(es), err)
	}
}

func TestDailyReportWritesNeverFollowALink(t *testing.T) {
	in := dailyFixture()
	t.Run("report", func(t *testing.T) {
		dir, target := t.TempDir(), plantTarget(t)
		if err := os.Symlink(target, filepath.Join(dir, "daily-"+in.Date+".md")); err != nil {
			t.Fatal(err)
		}
		path, wrote, err := writeDailyReportOnce(dir, in)
		mustBeUntouched(t, target)
		if err != nil || !wrote {
			t.Fatalf("write: %v %v", wrote, err)
		}
		mustBeOwnFile(t, path)
	})
	t.Run("now", func(t *testing.T) {
		dir, target := t.TempDir(), plantTarget(t)
		if err := os.Symlink(target, filepath.Join(dir, "daily-"+in.Date+".md")); err != nil {
			t.Fatal(err)
		}
		path, err := writeDailyReport(dir, in) // ##report daily --now
		mustBeUntouched(t, target)
		if err != nil {
			t.Fatal(err)
		}
		mustBeOwnFile(t, path)
	})
	t.Run("marker", func(t *testing.T) {
		dir, target := t.TempDir(), plantTarget(t)
		if err := os.Symlink(target, filepath.Join(dir, ".last-daily")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := writeDailyReportOnce(dir, in); err != nil {
			t.Fatal(err)
		}
		mustBeUntouched(t, target)
		mustBeOwnFile(t, filepath.Join(dir, ".last-daily"))
		if got := lastDailyReport(dir); got != in.Date {
			t.Errorf("marker reads %q, want %s", got, in.Date)
		}
	})
	t.Run("dir", func(t *testing.T) {
		parent, outside := t.TempDir(), t.TempDir()
		dir := filepath.Join(parent, "reports")
		if err := os.Symlink(outside, dir); err != nil {
			t.Fatal(err)
		}
		if _, _, err := writeDailyReportOnce(dir, in); err == nil {
			t.Error("a reports dir that is a link was written")
		}
		if _, err := writeDailyReport(dir, in); err == nil {
			t.Error("--now wrote into a reports dir that is a link")
		}
		mustBeEmptyDir(t, outside)
	})
	t.Run("new dir is owner-only", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "reports")
		if _, _, err := writeDailyReportOnce(dir, in); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("reports dir: %v, %v; want a 0700 dir", fi, err)
		}
		mustBeOwnFile(t, filepath.Join(dir, "daily-"+in.Date+".md"))
		mustBeOwnFile(t, filepath.Join(dir, ".last-daily"))
	})
}

func TestWeeklyDigestWritesNeverFollowALink(t *testing.T) {
	reply := &msg.MsgUsageSnapshotReply{Window: "week", SessionCostMicroUSD: 1_000, SessionTokens: 10}
	const week = "2026-W49"
	t.Run("digest", func(t *testing.T) {
		dir, target := t.TempDir(), plantTarget(t)
		if err := os.Symlink(target, filepath.Join(dir, "usage-"+week+".md")); err != nil {
			t.Fatal(err)
		}
		path, wrote, err := writeWeeklyDigest(dir, week, reply)
		mustBeUntouched(t, target)
		if err != nil || !wrote {
			t.Fatalf("write: %v %v", wrote, err)
		}
		mustBeOwnFile(t, path)
	})
	t.Run("marker", func(t *testing.T) {
		dir, target := t.TempDir(), plantTarget(t)
		if err := os.Symlink(target, filepath.Join(dir, ".last-digest")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := writeWeeklyDigest(dir, week, reply); err != nil {
			t.Fatal(err)
		}
		mustBeUntouched(t, target)
		mustBeOwnFile(t, filepath.Join(dir, ".last-digest"))
	})
	t.Run("dir", func(t *testing.T) {
		parent, outside := t.TempDir(), t.TempDir()
		dir := filepath.Join(parent, "reports")
		if err := os.Symlink(outside, dir); err != nil {
			t.Fatal(err)
		}
		if _, _, err := writeWeeklyDigest(dir, week, reply); err == nil {
			t.Error("a reports dir that is a link was written")
		}
		mustBeEmptyDir(t, outside)
	})
}

// returnsSoon runs f and fails the test with its message, or if it has not
// returned in 3 s (a blocked open or read of a FIFO; the FIFO's cleanup frees
// it). f never touches t: it may end after the test.
func returnsSoon(t *testing.T, what string, f func() string) {
	t.Helper()
	done := make(chan string, 1)
	go func() { done <- f() }()
	select {
	case m := <-done:
		if m != "" {
			t.Error(m)
		}
	case <-time.After(3 * time.Second):
		t.Errorf("%s hung on a FIFO", what)
	}
}

// plantFIFO makes a FIFO at p. held: the test keeps a writer open on it with
// text in it, so a reader that does not check the file type blocks on the
// read; else no writer, so an open without O_NONBLOCK blocks.
func plantFIFO(t *testing.T, p, text string, held bool) {
	t.Helper()
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if held {
		w, err := os.OpenFile(p, os.O_RDWR, 0) // never blocks
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.WriteString(text); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { w.Close() })
		return
	}
	t.Cleanup(func() { // free a reader stuck in open
		if w, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
	})
}

func TestReportReadsRefuseLinksAndFIFOs(t *testing.T) {
	const date = "2026-12-06"
	history := `{"started":"2026-12-05T20:00:00Z","ended":"2026-12-05T21:00:00Z","kind":"auto","recipe":"nightly-tests","cause":"done"}` + "\n"
	since := time.Date(2026, 12, 5, 7, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 6, 7, 0, 0, 0, time.UTC)

	t.Run("linked marker", func(t *testing.T) {
		dir := t.TempDir()
		real := filepath.Join(t.TempDir(), "elsewhere")
		os.WriteFile(real, []byte(date+"\n"), 0o600)
		os.Symlink(real, filepath.Join(dir, ".last-daily"))
		os.Symlink(real, filepath.Join(dir, ".last-digest"))
		if got := lastDailyReport(dir); got != "" {
			t.Errorf("daily marker through a link = %q", got)
		}
		if got := digestedWeek(dir); got != "" {
			t.Errorf("weekly marker through a link = %q", got)
		}
	})
	t.Run("linked history", func(t *testing.T) {
		real := filepath.Join(t.TempDir(), "run-history.jsonl")
		os.WriteFile(real, []byte(history), 0o600)
		p := filepath.Join(t.TempDir(), "run-history.jsonl")
		os.Symlink(real, p)
		if runs := readDailyRuns(p, since, until); len(runs) != 0 {
			t.Errorf("history through a link gave %d run(s)", len(runs))
		}
	})
	for _, held := range []bool{false, true} {
		name := "fifo with no writer"
		if held {
			name = "fifo with a writer"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			plantFIFO(t, filepath.Join(dir, ".last-daily"), date+"\n", held)
			plantFIFO(t, filepath.Join(dir, ".last-digest"), "2026-W49\n", held)
			hp := filepath.Join(dir, "run-history.jsonl")
			plantFIFO(t, hp, history, held)
			returnsSoon(t, "the daily marker read", func() string {
				if got := lastDailyReport(dir); got != "" {
					return fmt.Sprintf("daily marker from a FIFO = %q", got)
				}
				return ""
			})
			returnsSoon(t, "the weekly marker read", func() string {
				if got := digestedWeek(dir); got != "" {
					return fmt.Sprintf("weekly marker from a FIFO = %q", got)
				}
				return ""
			})
			returnsSoon(t, "the history read", func() string {
				if runs := readDailyRuns(hp, since, until); len(runs) != 0 {
					return fmt.Sprintf("history from a FIFO gave %d run(s)", len(runs))
				}
				return ""
			})
		})
	}
	t.Run("marker over 64 bytes", func(t *testing.T) {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, ".last-daily"), []byte(date+strings.Repeat(" ", 60)+"\n"), 0o600)
		if got := lastDailyReport(dir); got != "" {
			t.Errorf("a 71-byte marker read as %q", got)
		}
		os.WriteFile(filepath.Join(dir, ".last-daily"), []byte(date+"\n"), 0o600)
		if got := lastDailyReport(dir); got != date {
			t.Errorf("a plain marker read as %q", got)
		}
	})
}
