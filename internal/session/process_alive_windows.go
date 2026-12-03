// SPDX-License-Identifier: Apache-2.0

//go:build windows

package session

import (
	"errors"

	"golang.org/x/sys/windows"
)

// stillActive is GetExitCodeProcess's code for a process that has not exited (STILL_ACTIVE).
const stillActive = 259

// processAlive: Windows has no signal 0 (os.Process.Signal returns "not supported by
// windows" for it), so ask the process handle instead: it opens, and its exit code is
// still STILL_ACTIVE. A process that exited with code 259 reads as alive; the
// registry's PID start-time check (ProcessStart) still tells a recycled PID apart.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}

// hasGracefulSignal: Windows has no SIGTERM, so Terminate ends the process at once (G10 P2, WD-F1).
const hasGracefulSignal = false

// noSuchProcess reports os.FindProcess's error for a PID no process holds:
// OpenProcess answers ERROR_INVALID_PARAMETER (G10 run aba419a8,
// TestTerminate_AlreadyGone). Access denied is not this: that PID is live.
func noSuchProcess(err error) bool { return errors.Is(err, windows.ERROR_INVALID_PARAMETER) }
