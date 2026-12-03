// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package workspacecfg

import (
	"os"
	"syscall"
)

// openNoFollow opens a copy source inside root without following a final symlink (E2-4).
func openNoFollow(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

// createExcl creates a copy destination inside root: new only, never through a symlink, 0600.
func createExcl(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
}
