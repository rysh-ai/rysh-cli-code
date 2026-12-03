// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import "syscall"

// artifactNoFollow makes the artifact open refuse a symlink in the last path
// component (E7-ART I-5).
const artifactNoFollow = syscall.O_NOFOLLOW
