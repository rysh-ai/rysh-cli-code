// SPDX-License-Identifier: Apache-2.0

package channels

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// EnsureEmailRoot makes <ryshDir>/email (0700) with a .gitignore that keeps
// every file under it out of git, so a project that tracks .rysh/ never
// commits customer addresses or drafts (EM-CONV step 2).
func EnsureEmailRoot(ryshDir string) error {
	root := filepath.Join(ryshDir, "email")
	if err := ownerDir(root); err != nil {
		return err
	}
	gi := filepath.Join(root, ".gitignore")
	if _, err := os.Lstat(gi); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(gi, []byte("# rysh e-mail drafts and conversations, never commit these\n*\n"), 0o600)
}
