// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import "syscall"

// reportReadFlags: a planted link is not followed, a FIFO does not block.
const reportReadFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
