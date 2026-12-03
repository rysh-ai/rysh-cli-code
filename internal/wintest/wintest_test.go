// SPDX-License-Identifier: Apache-2.0

package wintest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// record captures what a helper logs and whether it skipped or failed.
type record struct {
	testing.TB
	logs           []string
	skipped, fatal bool
}

func (r *record) Helper()                 {}
func (r *record) Logf(f string, a ...any) { r.logs = append(r.logs, sprintf(f, a...)) }
func (r *record) Skipf(f string, a ...any) {
	r.logs = append(r.logs, sprintf(f, a...))
	r.skipped = true
	panic(stop{})
}
func (r *record) Fatalf(f string, a ...any) {
	r.logs = append(r.logs, sprintf(f, a...))
	r.fatal = true
	panic(stop{})
}

type stop struct{}

func run(r *record, f func()) {
	defer func() {
		if v := recover(); v != nil {
			if _, ok := v.(stop); !ok {
				panic(v)
			}
		}
	}()
	f()
}

func onWindows(t *testing.T, on bool) {
	old := windows
	windows = on
	t.Cleanup(func() { windows = old })
}

func TestPermDiffersChecksOnUnixAndSaysSoOnWindows(t *testing.T) {
	onWindows(t, false)
	r := &record{}
	if !PermDiffers(r, 0o644, 0o600) || PermDiffers(r, 0o600, 0o600) || len(r.logs) != 0 {
		t.Errorf("unix: a mode check must run, silently: %v", r.logs)
	}
	onWindows(t, true)
	r = &record{}
	if PermDiffers(r, 0o666, 0o600) {
		t.Error("windows: the bits mean nothing there; must not fail the test")
	}
	if len(r.logs) != 1 || !strings.HasPrefix(r.logs[0], NotChecked) {
		t.Errorf("windows: must say it did not check: %v", r.logs)
	}
}

func TestPermHas(t *testing.T) {
	onWindows(t, false)
	r := &record{}
	if !PermHas(r, 0o644, 0o077, false) || PermHas(r, 0o600, 0o077, true) {
		t.Error("unix: bits must be checked")
	}
	onWindows(t, true)
	r = &record{}
	if PermHas(r, 0o666, 0o077, false) || !PermHas(r, 0o444, 0o100, true) || !strings.HasPrefix(r.logs[0], NotChecked) {
		t.Errorf("windows: the caller's answer, said aloud: %v", r.logs)
	}
}

func TestNeedRepoFileSkipsOnlyOnWindowsAndOnlyWhenAbsent(t *testing.T) {
	present := filepath.Join(t.TempDir(), "x.go")
	os.WriteFile(present, nil, 0o600)
	absent := filepath.Join(t.TempDir(), "gone.go")
	onWindows(t, false)
	r := &record{}
	run(r, func() { NeedRepoFile(r, absent) })
	if r.skipped {
		t.Error("unix: a missing repo file must not skip (the test fails as before)")
	}
	onWindows(t, true)
	r = &record{}
	run(r, func() { NeedRepoFile(r, present) })
	if r.skipped {
		t.Error("windows: a present file must not skip")
	}
	r = &record{}
	run(r, func() { NeedRepoFile(r, absent) })
	if !r.skipped || !strings.Contains(r.logs[0], "NOT a pass") {
		t.Errorf("windows: an absent repo file must skip, saying NOT a pass: %v", r.logs)
	}
}

func TestNeedToolSkipsOnlyOnWindows(t *testing.T) {
	onWindows(t, false)
	r := &record{}
	run(r, func() { NeedTool(r, "no-such-tool-wintest") })
	if !r.fatal || r.skipped {
		t.Error("unix: a missing tool must fail the test")
	}
	onWindows(t, true)
	r = &record{}
	run(r, func() { NeedTool(r, "no-such-tool-wintest") })
	if !r.skipped || !strings.Contains(r.logs[0], "NOT a pass") {
		t.Errorf("windows: a missing tool must skip, saying NOT a pass: %v", r.logs)
	}
	// A tool that is surely there: this test binary, by its absolute path (the
	// Windows kit has no go on PATH).
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r = &record{}
	var p string
	run(r, func() { p = NeedTool(r, self) })
	if p == "" || r.skipped || r.fatal {
		t.Errorf("a present tool: path %q, skipped %v", p, r.skipped)
	}
}

func sprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }

func TestSetHomeSetsUserProfileOnWindows(t *testing.T) {
	onWindows(t, true)
	t.Setenv("USERPROFILE", "before")
	SetHome(t, "/h")
	if os.Getenv("HOME") != "/h" || os.Getenv("USERPROFILE") != "/h" {
		t.Errorf("windows: HOME %q USERPROFILE %q", os.Getenv("HOME"), os.Getenv("USERPROFILE"))
	}
}

func TestSetHomeLeavesUserProfileOnUnix(t *testing.T) {
	onWindows(t, false)
	t.Setenv("USERPROFILE", "before")
	SetHome(t, "/h")
	if os.Getenv("HOME") != "/h" || os.Getenv("USERPROFILE") != "before" {
		t.Errorf("unix: HOME %q USERPROFILE %q", os.Getenv("HOME"), os.Getenv("USERPROFILE"))
	}
}

func TestNeedSourceTreeSkipsOnWindowsOnlyWithoutAGoMod(t *testing.T) {
	onWindows(t, true)
	// A go.mod above the working directory, made here: the Windows kit runs
	// this binary with no source tree around it.
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(tree, "internal", "pkg")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(pkg)
	r := &record{}
	run(r, func() { NeedSourceTree(r) })
	if r.skipped {
		t.Error("windows with a source tree around: must not skip")
	}
	t.Chdir(t.TempDir())
	r = &record{}
	run(r, func() { NeedSourceTree(r) })
	if !r.skipped || !strings.Contains(r.logs[0], "NOT a pass") {
		t.Errorf("windows without a source tree: must skip, saying NOT a pass: %v", r.logs)
	}
	onWindows(t, false)
	r = &record{}
	run(r, func() { NeedSourceTree(r) })
	if r.skipped {
		t.Error("unix: never skips")
	}
}

func TestNeedScriptExecSkipsOnlyOnWindows(t *testing.T) {
	onWindows(t, true)
	r := &record{}
	run(r, func() { NeedScriptExec(r) })
	if !r.skipped || !strings.Contains(r.logs[0], "NOT a pass") {
		t.Errorf("windows: must skip, saying NOT a pass: %v", r.logs)
	}
	onWindows(t, false)
	r = &record{}
	run(r, func() { NeedScriptExec(r) })
	if r.skipped || r.fatal {
		t.Error("unix: never skips")
	}
}
