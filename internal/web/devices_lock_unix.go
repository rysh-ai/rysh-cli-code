// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package web

import (
	"fmt"
	"os"
	"syscall"
)

// openDevicesLock opens (creating, 0600) the registry's lock file without
// following a link at its name, and refuses anything but a regular file.
func openDevicesLock(name string) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("web devices lock: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("web devices lock %s is not a regular file", name)
	}
	return f, nil
}

// lockDevices waits for the exclusive lock.
func lockDevices(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }

func unlockDevices(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
