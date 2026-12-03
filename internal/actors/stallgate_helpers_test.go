// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// LT-TO2 (out/lt-to2-design.md): a test whose wait for a child process runs
// out asks whether that child ever ran. On this host a process start can
// stall for minutes before the program's own code runs (a host exec stall,
// out/lt-to-findings.md); such a run is not evidence either way.

// childWatch remembers the last pid a production pid hook reported, and the
// never-ran evidence atKill took when a launcher killed its child (LT-TO5).
// With a marker (a file the child's script writes on its first line) the
// evidence is that marker's absence from a live child instead; with a pidLog
// (a file each run of the script appends its pid to first) it is the
// child's pid missing from it.
type childWatch struct {
	pid    atomic.Int64
	marker string
	pidLog string
	mu     sync.Mutex
	killed string
}

// atKill is the OnTimeout hook: it probes the child just before the launcher
// kills it, so a child already killed no longer hides the stall.
func (w *childWatch) atKill(pid int) {
	why := ""
	switch {
	case w.pidLog != "":
		if neverLogged(pid, w.pidLog) {
			why = fmt.Sprintf("SKIP (host exec stall, NOT a pass): pid %d alive at the bound and its first line never logged it to %s", pid, filepath.Base(w.pidLog))
		}
	case w.marker != "":
		if neverStarted(pid, w.marker) {
			why = fmt.Sprintf("SKIP (host exec stall, NOT a pass): pid %d alive at the bound and its first line never wrote %s", pid, filepath.Base(w.marker))
		}
	default:
		if skip, v := stallVerdict(pid); skip {
			why = v
		}
	}
	if why != "" {
		w.mu.Lock()
		w.killed = why + " (probed when the launcher killed it)"
		w.mu.Unlock()
	}
}

// skipIfKilledUnstarted skips a test whose child the launcher killed before
// it ran; a test that gets past it FAILs as usual.
func skipIfKilledUnstarted(t *testing.T, w *childWatch) {
	t.Helper()
	if why := w.killedWhy(); why != "" {
		t.Skip(why)
	}
}

func (w *childWatch) killedWhy() string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.killed
}

func (w *childWatch) set(pid int) { w.pid.Store(int64(pid)) }

func (w *childWatch) get() int {
	if w == nil {
		return 0
	}
	return int(w.pid.Load())
}

// stallVerdict: skip when the child is alive and has never run its own code.
func stallVerdict(pid int) (skip bool, why string) {
	if pid <= 1 { // no child: never a stall (noChild)
		return false, ""
	}
	if never, etime := childNeverRan(pid); never {
		return true, fmt.Sprintf("SKIP (host exec stall, NOT a pass): pid %d alive %s with no CPU time, it never ran its own code", pid, etime)
	}
	// LT-TO3: a main process that ran but waits for a helper stuck in its
	// own start (a Chromium renderer or GPU process).
	if d, in, ok := stalledDescendant(pid); ok {
		return true, fmt.Sprintf("SKIP (host exec stall, NOT a pass): pid %d, a child of %d, alive %s with no CPU time, it never ran its own code", d, pid, in.AgeText)
	}
	return false, ""
}

// failOrSkipStalled ends a test whose wait for w's child ran out: a child
// that never ran SKIPS (NOT a pass); anything else goes to the load gate,
// which fails unless the machine is busy.
func failOrSkipStalled(t *testing.T, w *childWatch, format string, args ...any) {
	t.Helper()
	if why := w.killedWhy(); why != "" {
		t.Skipf("%s; "+format, append([]any{why}, args...)...)
	}
	if skip, why := stallVerdict(w.get()); skip {
		t.Skipf("%s; "+format, append([]any{why}, args...)...)
	}
	logWaitState(t) // LT-TO4: what the test waited on, before it fails
	failOrSkipUnderLoad(t, format, args...)
}

// execBounded runs a tool the test itself needs (ffprobe, ffmpeg) with a
// bound: past it the child is asked whether it ever ran (skip,
// NOT a pass) before it is killed and the test fails. combined merges
// stderr into the output, as CombinedOutput does.
func execBounded(t *testing.T, bound time.Duration, combined bool, name string, args ...string) ([]byte, error) {
	t.Helper()
	return execBoundedCmd(t, bound, combined, exec.Command(name, args...))
}

// execBoundedCmd is execBounded for a command the caller prepared (its Env,
// Dir); its Stdout and Stderr are set here.
func execBoundedCmd(t *testing.T, bound time.Duration, combined bool, cmd *exec.Cmd) ([]byte, error) {
	t.Helper()
	name := filepath.Base(cmd.Path)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if combined {
		cmd.Stderr = &out
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return out.Bytes(), err
	case <-time.After(bound):
	}
	skip, why := stallVerdict(cmd.Process.Pid)
	if !skip {
		logWaitState(t) // before the kill, while the tree is still there
	}
	_ = cmd.Process.Kill()
	<-done
	if skip {
		t.Skipf("%s; %s did not finish in %v", why, name, bound)
	}
	failOrSkipUnderLoad(t, "%s did not finish in %v", name, bound)
	return nil, nil
}

// boundedCleanup runs a cleanup step with a bound: a stalled stop is logged
// and left behind rather than holding the whole package run.
func boundedCleanup(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(slowHostWait):
		t.Logf("cleanup %q did not finish in %v; left behind", what, slowHostWait)
	}
}

// logWaitState puts dumpWaitState in the test log (LT-TO4).
func logWaitState(t *testing.T) {
	t.Helper()
	var b bytes.Buffer
	dumpWaitState(&b)
	t.Logf("LT-TO4 wait state at the bound:\n%s", b.String())
}
