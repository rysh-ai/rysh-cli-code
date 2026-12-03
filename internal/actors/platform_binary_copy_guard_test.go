// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// platformBinaryRead matches a test reading the bytes of a system binary, the
// first step of copying it to run under another name.
var platformBinaryRead = regexp.MustCompile(`(ReadFile|Open)\("/(usr/)?s?bin/`)

// TestNoTestCopiesAPlatformBinary: on macOS a copy of an Apple platform binary
// (/bin/sleep) is killed at exec by its launch constraint, and on darwin 27
// that kill crashes syspolicyd; until it respawns, the first exec of every new
// binary on the Mac stalls. In v0.2.24 cli-ci r3 and r4 that stall broke the
// daemontest remote-pane tests running beside actors. Tests build a stand-in
// instead (buildSleeper).
func TestNoTestCopiesAPlatformBinary(t *testing.T) {
	root := filepath.Join("..", "..")
	var hits []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test.go") || filepath.Base(p) == "platform_binary_copy_guard_test.go" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if platformBinaryRead.MatchString(line) {
				hits = append(hits, p+":"+strconv.Itoa(i+1)+": "+strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) > 0 {
		t.Fatalf("tests copy a platform binary (killed at exec on macOS, crashes syspolicyd); use buildSleeper:\n%s", strings.Join(hits, "\n"))
	}
}
