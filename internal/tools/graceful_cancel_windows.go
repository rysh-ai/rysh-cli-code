// SPDX-License-Identifier: Apache-2.0

//go:build windows

package tools

import (
	"os/exec"
	"time"
)

// gracefulCancel on Windows: SIGINT doesn't exist, so cancel keeps the
// runtime default (kill the process). WaitDelay bounds the wait as on unix: a
// child of the killed shell (bash -c "sleep 10") still holds the output pipe,
// and without it Wait sat out the child (G10: a 1 s timeout took 10 s).
// Killing the whole tree is follow-up item 5 (WIN-P).
func gracefulCancel(cmd *exec.Cmd) {
	cmd.WaitDelay = 3 * time.Second
}
