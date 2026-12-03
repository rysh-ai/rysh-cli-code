// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package boatmove

import (
	"os"
	"syscall"
)

// openNoFollow opens a file without following a symlink put in its place
// after it was checked.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}
