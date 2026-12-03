// SPDX-License-Identifier: Apache-2.0

package safegit

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// GT-1: every git rysh runs goes through this package. A direct exec of git
// anywhere else in the module's non-test code fails here.
var directGit = regexp.MustCompile(`exec\.Command(Context)?\([^)]*"git"`)

func TestNoDirectGitExec(t *testing.T) {
	wintest.NeedSourceTree(t) // scans the repository source
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root not found at %s", root)
	}
	var bad []string
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata", "vendor":
				return filepath.SkipDir
			}
			if filepath.Join(root, "internal", "safegit") == p {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if directGit.MatchString(line) {
				rel, _ := filepath.Rel(root, p)
				bad = append(bad, rel+":"+itoa(i+1))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Fatalf("git run outside internal/safegit (use safegit.Command):\n  %s", strings.Join(bad, "\n  "))
	}
}

func itoa(n int) string {
	s := ""
	for {
		s = string(rune('0'+n%10)) + s
		n /= 10
		if n == 0 {
			return s
		}
	}
}
