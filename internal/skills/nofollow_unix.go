// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package skills

import "syscall"

// oNoFollow makes an open refuse a symlink in the last path component.
const oNoFollow = syscall.O_NOFOLLOW

// writesSupported: the write paths run here (O_NOFOLLOW + the lstat checks).
var writesSupported = true
