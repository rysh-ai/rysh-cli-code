// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package sshtest

import (
	"os/exec"
	"syscall"
)

// ownGroup starts cmd as the leader of a new process group.
func ownGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// killGroup kills the process group pid leads — only when pid does lead its
// own group, which ownGroup made true for the wrapper this package started.
func killGroup(pid int) {
	if g, err := syscall.Getpgid(pid); err == nil && g == pid {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}
