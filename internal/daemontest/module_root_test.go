// SPDX-License-Identifier: Apache-2.0

package daemontest

import (
	"os"
	"path/filepath"
	"testing"
)

// moduleRoot must find the module however the test binary was built: under
// go test -trimpath the source paths in the binary are module-relative, so a
// root found from them is the package directory, not the module (speedup
// item 8: -trimpath stops a full rebuild on every new worktree path).
func TestModuleRootHoldsGoModUnderAnyBuildPath(t *testing.T) {
	root := moduleRoot()
	if !filepath.IsAbs(root) {
		t.Fatalf("moduleRoot() = %q, want an absolute path", root)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("moduleRoot() = %q holds no go.mod: %v", root, err)
	}
	if _, err := os.Stat(filepath.Join(root, "internal", "daemontest")); err != nil {
		t.Fatalf("moduleRoot() = %q is not this module's root: %v", root, err)
	}
}
