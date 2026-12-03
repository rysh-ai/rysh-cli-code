// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"os/exec"
	"syscall"
)

// ffmpegOwnGroup runs ffmpeg in its own process group, so the timeout in
// runFFmpeg ends everything it started (LT-TO4).
func ffmpegOwnGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
