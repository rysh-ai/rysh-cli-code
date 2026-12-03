// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package agentenv

import (
	"os"
	"syscall"
)

// SecretEnvSupported is nil where exec-clean can check a one-shot file's
// owner and mode bits.
func SecretEnvSupported() error { return nil }

// ownedByMe reports whether fi belongs to this process's user.
func ownedByMe(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
