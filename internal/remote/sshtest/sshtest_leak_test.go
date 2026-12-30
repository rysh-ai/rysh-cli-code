// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package sshtest

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TL (0.2.19): an sshd test listener outlived its test by days. sshd now runs
// under a wrapper that stops it when its stdin pipe closes, and the pipe's
// write end is held only by the test process — so the listener ends with the
// test process however that ends (cleanup, timeout panic, SIGKILL).
func TestSSHDStopsWhenItsOwnerGoesAway(t *testing.T) {
	srv := Start(t)
	data, err := os.ReadFile(filepath.Join(srv.Dir, "sshd.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	// What the kernel does when the test process dies: the write end closes.
	_ = srv.owner.Close()
	done := make(chan struct{})
	go func() { _ = srv.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the sshd wrapper did not end when its owner pipe closed")
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Errorf("sshd pid %d is still alive after its owner went away", pid)
	}
}

// qa F2 (TL review): when the wrapper does not stop sshd on EOF, cleanup's
// fallback must still end sshd — killing only /bin/sh orphans it.
func TestSSHDStopsWhenTheWrapperIgnoresItsOwner(t *testing.T) {
	origW, origG := sshdWrapper, stopGrace
	sshdWrapper = `"$1" -D -e -f "$2" & exec sleep 3600`
	stopGrace = 300 * time.Millisecond
	t.Cleanup(func() { sshdWrapper, stopGrace = origW, origG })
	srv := Start(t)
	pid := srv.PID()
	if pid <= 0 {
		t.Fatal("no sshd pid")
	}
	wrapper := srv.cmd.Process.Pid
	srv.stop()
	// SIGKILL is delivered at once; the process may still be visible until
	// it is reaped, so allow it a moment to go.
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		g, _ := syscall.Getpgid(pid)
		t.Errorf("sshd pid %d (group %d; wrapper group %d) survived the cleanup fallback", pid, g, wrapper)
	}
}

// sshd listens before it writes its pid file, and on a busy machine the gap is
// long enough to see. Start must wait for the pid, not read the file once.
func TestStartWaitsForALatePidFile(t *testing.T) {
	orig := sshdWrapper
	sshdWrapper = `f="${2%/*}/sshd.pid"
: > "$f"
"$1" -D -e -o PidFile=none -f "$2" &
p=$!
(sleep 1; echo "$p" > "$f") &
cat >/dev/null
kill "$p" 2>/dev/null
wait "$p"`
	t.Cleanup(func() { sshdWrapper = orig })
	if pid := Start(t).PID(); pid <= 0 || syscall.Kill(pid, 0) != nil {
		t.Fatalf("pid %d after Start, want the running sshd", pid)
	}
}
