// SPDX-License-Identifier: Apache-2.0

package approvals

import "golang.org/x/sys/unix"

// cloneFile makes dst an APFS clone of src: its own file, the same bytes, so
// the same signature as the image already running (E-113).
func cloneFile(src, dst string) error { return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW) }
