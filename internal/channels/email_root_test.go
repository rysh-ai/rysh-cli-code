// SPDX-License-Identifier: Apache-2.0

package channels

// EM-CONV step 2, W5: the e-mail root carries a .gitignore that ignores
// everything under it, and is 0700.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmailRootIsKeptOutOfGit(t *testing.T) {
	ryshDir := filepath.Join(t.TempDir(), ".rysh")
	if err := EnsureEmailRoot(ryshDir); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(ryshDir, "email")
	if fi, err := os.Stat(root); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("email root %v (err %v), want a 0700 directory", fi, err)
	}
	b, err := os.ReadFile(filepath.Join(root, ".gitignore"))
	if err != nil {
		t.Fatalf("no .gitignore in the email root: %v", err)
	}
	if !strings.Contains("\n"+string(b), "\n*\n") {
		t.Fatalf(".gitignore = %q, want a line \"*\"", b)
	}
	if err := EnsureEmailRoot(ryshDir); err != nil {
		t.Fatalf("a second call failed: %v", err)
	}
}
