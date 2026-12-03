// SPDX-License-Identifier: Apache-2.0

//go:build windows

package boatmove

import "os"

// openNoFollow: Windows has no O_NOFOLLOW; the Stat check after opening
// still refuses a non-regular file.
func openNoFollow(path string) (*os.File, error) { return os.Open(path) }
