// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A shell that never reached the line's first statement is a stall (SKIP); a
// shell that ran it and then hung is a real hang (no stall, so the test FAILs).
func TestAShellThatNeverStartedTheLineIsAStall(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	// Stands in for a shell stuck in its exec: it never runs its -c line.
	stuck := filepath.Join(dir, "stuck-sh")
	if err := os.WriteFile(stuck, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	timedOut, stall := runShellLineStarted(stuck, "true", os.Environ(), 2*time.Second, filepath.Join(dir, "a", "m"))
	if !timedOut || !strings.Contains(stall, "NOT a pass") || !strings.Contains(stall, "never reached") {
		t.Fatalf("stuck shell: timedOut=%v stall=%q, want a stall", timedOut, stall)
	}
	timedOut, stall = runShellLineStarted(sh, "sleep 30", os.Environ(), 2*time.Second, filepath.Join(dir, "b", "m"))
	if !timedOut || stall != "" {
		t.Fatalf("hung line: timedOut=%v stall=%q, want a timeout and no stall", timedOut, stall)
	}
	if timedOut, _ = runShellLineStarted(sh, "true", os.Environ(), 30*time.Second, filepath.Join(dir, "c", "m")); timedOut {
		t.Fatal("a quick line timed out")
	}
}
