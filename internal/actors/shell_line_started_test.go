// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// runShellLineStarted runs line like runShellLineGated, but its first
// statement is a shell builtin that writes started. After a timeout, no
// started file is positive evidence that the shell itself never ran (the host
// exec stall hit the shell, which the group probe never counts): a SKIP, NOT
// a pass (session-persist, 11-22: bash and zsh lines hung at load 2-3).
func runShellLineStarted(shPath, line string, env []string, timeout time.Duration, marker string) (timedOut bool, stall string) {
	dir := filepath.Dir(marker)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return runShellLineGated(shPath, line, env, timeout, marker)
	}
	started := filepath.Join(dir, "shell-started")
	timedOut, stall = runShellLineGated(shPath, ": > "+shellQuote(started)+"; "+line, env, timeout, marker)
	if timedOut && stall == "" {
		if _, err := os.Stat(started); err != nil {
			stall = fmt.Sprintf("SKIP (host exec stall, NOT a pass): %s never reached the line's first statement in %v (no marker)", filepath.Base(shPath), timeout)
		}
	}
	return timedOut, stall
}
