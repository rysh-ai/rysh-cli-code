// SPDX-License-Identifier: Apache-2.0

package forge

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/approvals"
)

// TestMain keeps every test off the real $HOME/.rysh/approvals.json.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "forge-approvals-")
	if err != nil {
		panic(err)
	}
	approvals.File = func() string { return filepath.Join(dir, "approvals.json") }
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
