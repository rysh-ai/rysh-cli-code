// SPDX-License-Identifier: Apache-2.0

package session

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

// G10 (11-20, WIN-P P2 / WD-F1): Terminate must stop a live process on every platform. The child is this test
// binary re-run as a helper that just waits, so the test needs no sleep/sh on the host (a bare Windows host has
// neither); on Windows the old code failed at once on SIGTERM ("not supported by windows").
func TestTerminateStopsALiveHelperProcess(t *testing.T) {
	if os.Getenv("RYSH_SESSION_TERMINATE_HELPER") == "1" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTerminateStopsALiveHelperProcess$")
	cmd.Env = append(os.Environ(), "RYSH_SESSION_TERMINATE_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	pid := cmd.Process.Pid
	if !ProcessAlive(pid) {
		t.Fatalf("helper %d not alive right after start", pid)
	}
	if err := Terminate(pid, 2*time.Second); err != nil {
		t.Fatalf("Terminate(%d): %v", pid, err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("helper %d still running 10 s after Terminate", pid)
	}
	if ProcessAlive(pid) {
		t.Errorf("ProcessAlive(%d) = true after Terminate", pid)
	}
}
