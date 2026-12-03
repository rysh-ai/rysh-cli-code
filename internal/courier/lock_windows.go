// SPDX-License-Identifier: Apache-2.0

//go:build windows

package courier

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// lockFileEx is a test seam.
var lockFileEx = windows.LockFileEx

// LockPane takes the per-pane listener lock, so one agent has exactly one
// listener (WIN-P P4: it was only a file on Windows, so a second listener got
// it too). LockFileEx with FAIL_IMMEDIATELY is the exclusive, non-blocking
// lock flock gives on POSIX; ok=false means another listener holds it
// (ERROR_LOCK_VIOLATION); any other failure is returned (WIN-P P4b). The
// returned file must stay open for as long as the lock is wanted; Windows
// drops the lock when the handle closes or the process exits.
func LockPane(path string) (f *os.File, ok bool, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	f, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, false, err
	}
	ol := new(windows.Overlapped)
	if err := lockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, ol); err != nil {
		f.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return f, true, nil
}
