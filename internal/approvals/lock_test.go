// SPDX-License-Identifier: Apache-2.0

package approvals

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// A writer waits for the approvals lock only so long: a holder that never
// lets go (a hung CLI, a stopped daemon) makes Record fail with ErrLocked
// instead of hanging the caller, and the lock is usable again once released.
func TestRecordGivesUpOnALockHeldTooLong(t *testing.T) {
	file := filepath.Join(t.TempDir(), "approvals.json")
	t.Setenv("RYSH_APPROVALS_FILE", file)
	prev := lockWait
	lockWait = 200 * time.Millisecond
	t.Cleanup(func() { lockWait = prev })

	// A second open of the lock file conflicts like another process would:
	// flock and LockFileEx both lock per open file, not per process.
	release, err := lockFile(file)
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(t.TempDir(), "proj", ".rysh", "mcp.json")
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- Record("mcp", store, "a", "h") }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrLocked) {
			release()
			t.Fatalf("Record under a held lock: %v, want ErrLocked", err)
		}
		if waited := time.Since(start); waited < lockWait {
			release()
			t.Fatalf("Record gave up after %v, before the %v wait", waited, lockWait)
		}
	case <-time.After(10 * time.Second):
		release()
		t.Fatal("Record still waits for a lock held past its bound")
	}
	release()

	if err := Record("mcp", store, "a", "h"); err != nil {
		t.Fatalf("Record after the lock was released: %v", err)
	}
	if ok, why := Check("mcp", store, "a", "h", "approve"); !ok {
		t.Fatalf("the approval was not kept: %s", why)
	}
}
