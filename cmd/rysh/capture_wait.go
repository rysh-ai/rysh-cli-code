// SPDX-License-Identifier: Apache-2.0

package main

// `rysh wait --capture <pane|file>` — block until a `##cmd … --capture` run
// has ended (0.2.19 O1).
//
// ##cmd capture reads a capture file once; the wait for the run to end was
// left to the caller (internal/actors/cmd_capture.go), and a caller with no
// timers had nothing to wake it: rysh-deployer sat ~60 min on a remote hx.sh
// run that had long finished (C8 x866, 2026-11-12). This is that wait. It
// runs outside the daemon, so it blocks no workspace, and it never polls: it
// reads the file once, then again only when the filesystem says the file
// changed (fsnotify: kqueue on macOS, inotify on Linux), until the
// done-sentinel line is there or --timeout passes.
//
// Exit codes are `rysh wait`'s: 0 the run ended with status 0, 1 it ended
// with another status (printed) or the wait failed, 5 timeout.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/rysh-ai/rysh-cli-code/internal/actors"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
)

// waitCaptureDefaultTimeout is longer than a pane wait's: a captured run is a
// build, a test suite or a remote deploy, and it is waited on in the
// background.
const waitCaptureDefaultTimeout = 2 * time.Hour

// captureReadFile reads one capture; tests count the calls.
var captureReadFile = actors.ReadCaptureFile

// captureFileBusy reports a read refused because another process still holds
// the file: on Windows a rename into place or a writer shares-locks it for a
// moment (G10 run aba419a8, TestCaptureWaitFileReplacedByNewRun). Never true
// on unix. A seam, so the retry is tested on every OS.
var captureFileBusy = fileBusy

// captureBusyTries x captureBusyPause bounds how long a read waits out a
// held file. It is a settle after a change the filesystem reported, not a
// poll: a file that stays held is an error, as before.
const (
	captureBusyTries = 40
	captureBusyPause = 25 * time.Millisecond
)

// captureReadSettled is captureReadFile, retried while the file is held.
func captureReadSettled(path string) (actors.CaptureFile, error) {
	c, err := captureReadFile(path)
	for i := 0; err != nil && captureFileBusy(err) && i < captureBusyTries; i++ {
		time.Sleep(captureBusyPause)
		c, err = captureReadFile(path)
	}
	return c, err
}

// captureWaitOutcome is how a capture wait ended.
type captureWaitOutcome struct {
	Status     string // done | timeout
	ExitCode   int
	ExitStatus int // the captured run's exit status; meaningful when done
	PaneID     string
	Path       string
	WaitedMs   int64
	Body       string
	Truncated  int64
}

// captureWait blocks until the capture file at path carries its sentinel, or
// timeout passes. The file must exist: --capture creates it when it starts.
func captureWait(path string, timeout time.Duration) (captureWaitOutcome, error) {
	start := time.Now()
	path, err := filepath.Abs(path)
	if err != nil {
		return captureWaitOutcome{}, err
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return captureWaitOutcome{}, err
	}
	defer w.Close()
	// The directory sees a new run's file appear (create, rename into place);
	// the file itself is watched too, because kqueue reports writes only for
	// files it watches. Both are added before the first read, so a change
	// between the read and the wait still wakes it.
	if err := w.Add(filepath.Dir(path)); err != nil {
		return captureWaitOutcome{}, err
	}
	_ = w.Add(path)
	c, err := captureReadSettled(path)
	if err != nil {
		return captureWaitOutcome{}, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for !c.Done {
		select {
		case ev, ok := <-w.Events:
			if !ok {
				return captureWaitOutcome{}, errors.New("file watcher closed")
			}
			if filepath.Clean(ev.Name) != path {
				continue
			}
			if ev.Has(fsnotify.Create) {
				_ = w.Add(path) // a new file: watch it for writes
			}
			next, rerr := captureReadSettled(path)
			if errors.Is(rerr, os.ErrNotExist) {
				continue // removed or mid-rename; its successor raises its own event
			}
			if rerr != nil {
				return captureWaitOutcome{}, rerr
			}
			c = next
		case werr, ok := <-w.Errors:
			if ok {
				return captureWaitOutcome{}, fmt.Errorf("watch %s: %w", path, werr)
			}
		case <-timer.C:
			return captureOutcome(c, "timeout", runExitTimeout, start), nil
		}
	}
	code := runExitDone
	if c.Status != 0 {
		code = runExitError
	}
	return captureOutcome(c, "done", code, start), nil
}

func captureOutcome(c actors.CaptureFile, status string, code int, start time.Time) captureWaitOutcome {
	return captureWaitOutcome{
		Status: status, ExitCode: code, ExitStatus: c.Status,
		PaneID: c.PaneID, Path: c.Path, Body: c.Body, Truncated: c.Truncated,
		WaitedMs: time.Since(start).Milliseconds(),
	}
}

// resolveCaptureArg takes a capture file's path, or a pane id or unambiguous
// prefix whose capture lives under baseDir/.rysh/captures.
func resolveCaptureArg(arg, baseDir string) (string, error) {
	if strings.Contains(arg, string(filepath.Separator)) || strings.HasSuffix(arg, ".out") {
		if _, err := os.Stat(arg); err != nil {
			return "", err
		}
		return arg, nil
	}
	return actors.FindCapture(baseDir, arg)
}

// captureWaitText is the plain-text result: the state line, the path, then
// the output (its tail when long), as ##cmd capture prints one capture.
func captureWaitText(o captureWaitOutcome) string {
	var b strings.Builder
	waited := (time.Duration(o.WaitedMs) * time.Millisecond).Round(time.Millisecond)
	if o.Status == "done" {
		fmt.Fprintf(&b, "[wait] capture %s: exit %d (waited %s)\n", o.PaneID, o.ExitStatus, waited)
	} else {
		fmt.Fprintf(&b, "[wait] capture %s: still running after %s (timeout)\n", o.PaneID, waited)
	}
	fmt.Fprintf(&b, "  %s\n", o.Path)
	if o.Truncated > 0 {
		fmt.Fprintf(&b, "  (tail only: %d earlier byte(s) omitted — read the file for all of it)\n", o.Truncated)
	}
	if o.Body != "" {
		b.WriteString(o.Body)
		if !strings.HasSuffix(o.Body, "\n") {
			b.WriteString("\n")
		}
	}
	return b.String()
}

// runWaitCapture implements `rysh wait --capture`. It returns the exit code.
func runWaitCapture(opts waitOptions) (int, error) {
	base := opts.Dir
	if base == "" {
		base = mustGetwd()
	}
	path, err := resolveCaptureArg(opts.Capture, base)
	if err != nil {
		return runExitError, err
	}
	o, err := captureWait(path, opts.Timeout)
	if err != nil {
		return runExitError, err
	}
	if opts.JSON {
		fmt.Println(jsonLine(struct {
			Status     string `json:"status"`
			ExitCode   int    `json:"exit_code"`
			ExitStatus *int   `json:"exit_status,omitempty"`
			PaneID     string `json:"pane_id"`
			Path       string `json:"path"`
			WaitedMs   int64  `json:"waited_ms"`
		}{o.Status, o.ExitCode, exitStatusPtr(o), o.PaneID, o.Path, o.WaitedMs}))
		return o.ExitCode, nil
	}
	fmt.Print(progname.Rewrite(captureWaitText(o)))
	return o.ExitCode, nil
}

func exitStatusPtr(o captureWaitOutcome) *int {
	if o.Status != "done" {
		return nil
	}
	s := o.ExitStatus
	return &s
}
