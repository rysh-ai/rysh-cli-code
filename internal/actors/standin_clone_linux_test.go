// SPDX-License-Identifier: Apache-2.0

package actors

import "os"

// cloneFile makes dst a hard link to src; /proc/<pid>/exe names the path it
// was exec'd through.
func cloneFile(src, dst string) error { return os.Link(src, dst) }
