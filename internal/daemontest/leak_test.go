// SPDX-License-Identifier: Apache-2.0

package daemontest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/session"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// TL (0.2.19, rr-order-188): daemons, create clients and sshd listeners from
// these tests outlived their tests by up to 23.8 days (13 dt-* daemons,
// ~3.9 GiB). These tests pin the fixes: a stop that leaves the daemon alive is
// an error, and a session whose owning test process is gone is swept.

// deadPID returns the pid of a process that has exited, and its old start
// time is unknowable — exactly what a crashed test binary leaves behind.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(wintest.NeedTool(t, "true"))
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func daemonPID(t *testing.T, s *Session) session.Record {
	t.Helper()
	rec, err := s.record()
	if err != nil || rec.PID <= 0 {
		t.Fatalf("session %s: no daemon pid in its record (%+v, %v)", s.Name, rec, err)
	}
	return rec
}

func TestStopLeavesNoDaemon(t *testing.T) {
	requireSupported(t)
	s, err := start(Binary(t), "stopleaves", "")
	if err != nil {
		t.Fatal(err)
	}
	rec := daemonPID(t, s)
	if err := s.stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if session.ProcessAlive(rec.PID) {
		if st, ok := session.ProcessStart(rec.PID); ok && st == rec.PIDStart {
			t.Fatalf("daemon pid %d outlived stop", rec.PID)
		}
	}
	if _, err := os.Stat(s.Dir); !os.IsNotExist(err) {
		t.Errorf("session dir %s survived stop: %v", s.Dir, err)
	}
	if live := liveSessions(); len(live) != 0 && live[0] == s {
		t.Error("a stopped session is still registered for Main to stop")
	}
}

func TestOwnerFile(t *testing.T) {
	dir := t.TempDir()
	if err := writeOwner(dir); err != nil {
		t.Fatal(err)
	}
	if alive, known := ownerAlive(dir); !known || !alive {
		t.Errorf("our own process must read as a live owner: alive=%v known=%v", alive, known)
	}
	pid := deadPID(t)
	if err := os.WriteFile(filepath.Join(dir, ownerFileName), []byte(strconv.Itoa(pid)+" 12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if alive, known := ownerAlive(dir); !known || alive {
		t.Errorf("an exited owner must read as dead: alive=%v known=%v", alive, known)
	}
	if _, known := ownerAlive(t.TempDir()); known {
		t.Error("a dir with no owner file (an older run's) must be unknown, never swept")
	}
}

func TestSweepStopsSessionsOfADeadOwner(t *testing.T) {
	requireSupported(t)
	bin := Binary(t)
	orphan, err := start(bin, "sweeporphan", "")
	if err != nil {
		t.Fatal(err)
	}
	unregister(orphan) // as if its test binary had died
	kept, err := start(bin, "sweepkept", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = kept.stop() })
	orphanRec := daemonPID(t, orphan)
	keptRec := daemonPID(t, kept)

	// The orphan's owner is a process that has exited.
	if err := os.WriteFile(filepath.Join(orphan.Dir, ownerFileName), []byte(strconv.Itoa(deadPID(t))+" 12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n := sweep(bin)
	if n < 1 {
		t.Errorf("sweep stopped %d session(s), want the orphan", n)
	}
	deadline := time.Now().Add(10 * time.Second)
	for session.ProcessAlive(orphanRec.PID) && time.Now().Before(deadline) {
		if st, ok := session.ProcessStart(orphanRec.PID); !ok || st != orphanRec.PIDStart {
			break // gone, or the pid is someone else's now
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st, ok := session.ProcessStart(orphanRec.PID); ok && st == orphanRec.PIDStart {
		t.Errorf("the orphan's daemon (pid %d) survived the sweep", orphanRec.PID)
	}
	if _, err := os.Stat(orphan.Dir); !os.IsNotExist(err) {
		t.Errorf("the orphan's dir survived the sweep: %v", err)
	}
	// A session whose owner is alive (this test) is never touched.
	if st, ok := session.ProcessStart(keptRec.PID); !ok || st != keptRec.PIDStart {
		t.Error("the sweep stopped a session whose owner is alive")
	}
}

func TestWatchdogDelay(t *testing.T) {
	for _, c := range []struct{ timeout, want time.Duration }{
		{0, 0}, // no -test.timeout: no watchdog
		{10 * time.Minute, 9*time.Minute + 30*time.Second},
		{40 * time.Second, 30 * time.Second}, // short timeouts keep a quarter
	} {
		if got := watchdogDelay(c.timeout); got != c.want {
			t.Errorf("watchdogDelay(%s) = %s, want %s", c.timeout, got, c.want)
		}
	}
}

// qa F1 (TL review): a start time we could not read must never make a live
// owner look dead — that would sweep the sessions of a test still running.
func TestOwnerWithoutAStartTimeIsNeverSwept(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ownerFileName), []byte(strconv.Itoa(os.Getpid())+" 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, known := ownerAlive(dir); known {
		t.Error("an owner file with start 0 must be unknown (never swept)")
	}
	orig := processStart
	processStart = func(int) (int64, bool) { return 0, false }
	t.Cleanup(func() { processStart = orig })
	dir = t.TempDir()
	if err := writeOwner(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ownerFileName)); !os.IsNotExist(err) {
		t.Errorf("writeOwner without a start time must write no owner file: %v", err)
	}
}
