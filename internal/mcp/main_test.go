// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/approvals"
)

// TestMain keeps every test off the real $HOME/.rysh/approvals.json:
// approvals go to a temp dir unless a test points them elsewhere.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "mcp-approvals-")
	if err != nil {
		panic(err)
	}
	approvals.File = func() string { return filepath.Join(dir, "approvals.json") }
	// No test reaches the real OS keychain (MCP-OAUTH-B).
	newTokenStore = func() TokenStore { return newMemTokenStore() }
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
