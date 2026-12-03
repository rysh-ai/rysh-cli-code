// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package agentenv

import (
	"os"
	"syscall"
)

// keepAcrossExec clears FD_CLOEXEC so the exec'd TUI inherits the lease.
func keepAcrossExec(f *os.File) error {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_SETFD, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
