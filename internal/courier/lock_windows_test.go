// SPDX-License-Identifier: Apache-2.0

//go:build windows

package courier

import (
	"errors"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// WIN-P P4b: only ERROR_LOCK_VIOLATION means another listener holds the
// lock; any other LockFileEx failure is a real error the caller sees.
func TestLockPaneReturnsALockFailureThatIsNotHeld(t *testing.T) {
	old := lockFileEx
	t.Cleanup(func() { lockFileEx = old })
	lockFileEx = func(windows.Handle, uint32, uint32, uint32, uint32, *windows.Overlapped) error {
		return windows.ERROR_ACCESS_DENIED
	}
	f, ok, err := LockPane(filepath.Join(t.TempDir(), "pane.lock"))
	if f != nil || ok || !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("LockPane = (%v, %v, %v), want (nil, false, ERROR_ACCESS_DENIED)", f, ok, err)
	}
}

func TestLockPaneHeldByAnotherListenerIsNotAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pane.lock")
	first, ok, err := LockPane(path)
	if err != nil || !ok {
		t.Fatalf("first LockPane = (%v, %v), want (true, nil)", ok, err)
	}
	defer first.Close()
	second, ok, err := LockPane(path)
	if second != nil || ok || err != nil {
		t.Fatalf("second LockPane = (%v, %v, %v), want (nil, false, nil)", second, ok, err)
	}
}
