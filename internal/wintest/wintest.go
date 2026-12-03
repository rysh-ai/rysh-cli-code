// SPDX-License-Identifier: Apache-2.0

// Package wintest gives tests one honest form for what a Windows run cannot
// check (WIN-T, desktop's G10 runs). Every helper says on Windows what it did
// not check; nothing here turns a Windows run into a pass of the thing skipped.
// It changes nothing on unix: there each check runs as before.
//
// The G10 Windows kit is test binaries only: no source tree and no POSIX tools
// on the host (security-lead ledger 419), and Windows has no POSIX permission
// bits (Go reports 0666, or 0444 for a read-only file).
package wintest

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// NotChecked is the prefix of every line this package logs for a check it did
// not make, so a Windows run can count them.
const NotChecked = "NOT CHECKED on windows"

// windows is a seam: the unit tests run the Windows branch on any host.
var windows = runtime.GOOS == "windows"

// PermDiffers reports whether mode's permission bits differ from want. On
// Windows the bits carry no meaning, so it logs NotChecked and reports false:
// file privacy there is a product question (WIN-P), not this test's.
func PermDiffers(t testing.TB, mode fs.FileMode, want fs.FileMode) bool {
	t.Helper()
	if windows {
		t.Logf("%s: file mode (want %#o; POSIX bits do not apply, WIN-P owns file privacy there)", NotChecked, want)
		return false
	}
	return mode.Perm() != want
}

// PermHas reports whether any of bits is set in mode (e.g. 0o077: readable by
// others; 0o100: executable). On Windows it logs NotChecked and reports
// whenNotChecked, the answer that lets the test go on.
func PermHas(t testing.TB, mode fs.FileMode, bits fs.FileMode, whenNotChecked bool) bool {
	t.Helper()
	if windows {
		t.Logf("%s: file mode bits %#o (POSIX bits do not apply)", NotChecked, bits)
		return whenNotChecked
	}
	return mode.Perm()&bits != 0
}

// NeedRepoFile skips the test on Windows when path (a file of the source tree
// the test reads) is absent: the Windows kit ships no source tree. The skip
// says it is not a pass. Elsewhere it does nothing; the test reads the file and
// fails as before when it is missing.
func NeedRepoFile(t testing.TB, path string) {
	t.Helper()
	if !windows {
		return
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		t.Skipf("SKIP on windows (NOT a pass): %s is a source-tree file and the Windows kit ships test binaries only", path)
	}
}

// NeedTool returns the path of the program name. On Windows, when it is not on
// PATH (the kit has no POSIX tools), the test is skipped and says it is not a
// pass. Elsewhere a missing program fails the test, as an exec would have.
func NeedTool(t testing.TB, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err == nil {
		return p
	}
	if windows {
		t.Skipf("SKIP on windows (NOT a pass): %s is not on PATH on this host", name)
	}
	t.Fatalf("%s is not on PATH: %v", name, err)
	return ""
}

// Program is unixPath on unix (the test keeps its exact program), and on
// Windows the program name as NeedTool finds it on PATH, or a stated skip.
func Program(t testing.TB, unixPath, name string) string {
	t.Helper()
	if !windows {
		return unixPath
	}
	return NeedTool(t, name)
}

// SetHome points the home directory at dir for the rest of the test: HOME,
// and on Windows also USERPROFILE, where os.UserHomeDir reads it (desktop,
// G10: a HOME-only test resolved the service account's profile instead).
func SetHome(t testing.TB, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	if windows {
		t.Setenv("USERPROFILE", dir)
	}
}

// NeedSourceTree skips the test on Windows when there is no source tree
// around it (no go.mod above the package directory): the test reads files of
// the repository, and the G10 kit ships test binaries only (security-lead
// ledger 419). The skip says it is not a pass. Elsewhere it does nothing.
func NeedSourceTree(t testing.TB) {
	t.Helper()
	if !windows {
		return
	}
	dir, err := os.Getwd()
	for err == nil {
		if _, e := os.Stat(filepath.Join(dir, "go.mod")); e == nil {
			return
		}
		up := filepath.Dir(dir)
		if up == dir {
			break
		}
		dir = up
	}
	t.Skipf("SKIP on windows (NOT a pass): the test reads repository files and this host has no source tree")
}

// AbsPath turns a test's unix absolute path literal into one that is absolute
// on this host: unchanged on unix, C:\ plus the same parts on Windows.
func AbsPath(unixPath string) string {
	if !windows {
		return unixPath
	}
	return `C:` + filepath.FromSlash(unixPath)
}

// NeedScriptExec skips the test on Windows, where it would run a "#!" script
// as a program: Windows execs no shebang script. The skip says it is not a
// pass. Elsewhere it does nothing.
func NeedScriptExec(t testing.TB) {
	t.Helper()
	if windows {
		t.Skipf("SKIP on windows (NOT a pass): the test runs a #! script as a program, which Windows cannot exec")
	}
}
