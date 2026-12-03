// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package session

import (
	"os"
	"syscall"
)

// processAlive: signal 0 reaches the process. A zombie (exited but not yet reaped
// by its parent) counts as DEAD: signal 0 succeeds on zombies, but the process can
// never run again. Treating zombies as alive made Terminate report "still alive
// after SIGKILL" (delete-session bailed without removing the record) and made
// spawn/attach believe a dead daemon was still serving its session.
func processAlive(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Since Go 1.23, FindProcess holds a pidfd that only Release (or a GC
	// finalizer) closes. The daemon calls this every couple of seconds per
	// pane with more than one size claim, so without Release the pidfds pile
	// up between GCs — a 45-day daemon held 11 open on one attached TUI.
	defer func() { _ = process.Release() }()
	if process.Signal(syscall.Signal(0)) != nil {
		return false
	}
	return !processZombie(pid)
}

// hasGracefulSignal: SIGTERM exists here, so Terminate asks first and escalates to SIGKILL.
const hasGracefulSignal = true

// noSuchProcess: os.FindProcess does not fail on unix, so no error means a
// PID no process holds.
func noSuchProcess(error) bool { return false }
