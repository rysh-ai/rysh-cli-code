// SPDX-License-Identifier: Apache-2.0

//go:build windows

package actors

// artifactNoFollow: Windows has no O_NOFOLLOW. readArtifactFile still refuses a
// symlink (Lstat before the open) and re-checks the open handle with
// os.SameFile + IsRegular, like cmd/rysh/connect_file.go.
const artifactNoFollow = 0
