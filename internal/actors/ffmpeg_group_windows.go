// SPDX-License-Identifier: Apache-2.0

//go:build windows

package actors

import "os/exec"

// ffmpegOwnGroup: on windows the context's default kill of ffmpeg is used.
func ffmpegOwnGroup(cmd *exec.Cmd) {}
