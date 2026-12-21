// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// security-lead-rysh-code 15828 LOW-1: Approve records an approval with no
// user act. It exists for tests (registry's SKILL-STORE upgrade test); the
// only production approve is `##mcp approve` inside this package. Any call of
// mcp.Approve from a non-test file outside internal/mcp fails here.
var approveCall = regexp.MustCompile(`\bmcp\.Approve\(`)

// approveCallers lists the non-test .go files under root, outside
// internal/mcp, that call mcp.Approve.
func approveCallers(root string) ([]string, error) {
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "internal/mcp" || strings.HasPrefix(d.Name(), ".") || d.Name() == "vendor" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if approveCall.Match(b) {
			bad = append(bad, rel)
		}
		return nil
	})
	return bad, err
}

func TestApproveIsCalledOnlyByTests(t *testing.T) {
	wintest.NeedSourceTree(t)
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("no go.mod at %s: %v", root, err)
	}
	// Guard: the scanner finds a call in a planted production file, and skips
	// test files and internal/mcp itself.
	fake := t.TempDir()
	for rel, body := range map[string]string{
		"go.mod":                  "module x\n",
		"internal/web/x.go":       "package web\nfunc f() { _ = mcp.Approve(d, s) }\n",
		"internal/web/x_test.go":  "package web\nfunc g() { _ = mcp.Approve(d, s) }\n",
		"internal/mcp/manager.go": "package mcp\nfunc h() { _ = mcp.Approve(d, s) }\n",
		"internal/registry/ok.go": "package registry\nfunc k() { _ = mcp.Trusted(d, s) }\n",
	} {
		p := filepath.Join(fake, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := approveCallers(fake); err != nil || len(got) != 1 || got[0] != "internal/web/x.go" {
		t.Fatalf("guard: scanner found %v (err %v), want only internal/web/x.go", got, err)
	}

	bad, err := approveCallers(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Errorf("mcp.Approve approves with no user act and is for tests only; called from %v", bad)
	}
}
