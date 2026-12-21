// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package needsyou

import "syscall"

// markerOpenFlags: a planted link is not followed, a FIFO does not block.
const markerOpenFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
