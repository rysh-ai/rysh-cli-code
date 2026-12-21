// SPDX-License-Identifier: Apache-2.0

package actors

import "golang.org/x/sys/unix"

// cloneFile makes dst an APFS clone of src: its own file, the same bytes.
func cloneFile(src, dst string) error { return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW) }
