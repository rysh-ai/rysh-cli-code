// SPDX-License-Identifier: Apache-2.0

//go:build windows

package main

import (
	"errors"
	"syscall"
)

// errorSharingViolation is ERROR_SHARING_VIOLATION (winerror.h 32): the file
// is open by another process in a mode that refuses this open.
const errorSharingViolation = syscall.Errno(32)

// fileBusy reports a read refused because another process holds the file.
func fileBusy(err error) bool { return errors.Is(err, errorSharingViolation) }
