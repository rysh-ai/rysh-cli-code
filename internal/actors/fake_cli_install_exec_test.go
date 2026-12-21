// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// keptFixtures holds the fake homes of tests that run a stand-in from a fake
// CLI install location (~/.local/share/claude/versions/<ver>). On macOS
// Gatekeeper rejects and XProtect flags such a binary, and syspolicyd keeps
// scanning it after the test has killed and reaped it; when the test's TempDir
// is already gone, syspolicyd crashes on the vanished file, and two crashes in a
// second make launchd hold it back for 20 minutes, during which every new exec
// on the Mac stalls (v0.2.24 cli-ci r5: the daemontest remote-ssh tests failed
// in that hole). So these fixtures outlive their test: they are removed once,
// after the whole package has run, and a pause after the last test.
var (
	keptFixturesOnce sync.Once
	keptFixtures     string
)

// keptFixturesPause is how long the files stay after the last test.
const keptFixturesPause = 3 * time.Second

// keptFixtureDir returns a fresh directory, under keptFixtures, that is not
// removed at the end of the test (see keptFixtures).
func keptFixtureDir(t *testing.T) string {
	t.Helper()
	keptFixturesOnce.Do(func() {
		d, err := os.MkdirTemp("", "actors-kept-fixtures-")
		if err != nil {
			t.Fatalf("kept fixtures: %v", err)
		}
		keptFixtures = d
	})
	d, err := os.MkdirTemp(keptFixtures, strings.ReplaceAll(t.Name(), "/", "_")+"-")
	if err != nil {
		t.Fatalf("kept fixture dir: %v", err)
	}
	return d
}

// removeKeptFixtures runs from TestMain after m.Run.
func removeKeptFixtures() {
	if keptFixtures == "" {
		return
	}
	time.Sleep(keptFixturesPause)
	_ = os.RemoveAll(keptFixtures)
}

// fakeInstallMarker is how a test lays out the native installer's location.
const fakeInstallMarker = `".local", "share", "claude", "versions"`

// execMarkers are the calls that build or start a stand-in binary.
var execMarkers = []string{"buildSleeper(", "startProgramAs(", "startExe(", "startOwnChild(", "exec.Command(", "launchRaw("}

// TestFakeCLIInstallFixturesOutliveTheirTest: every function in this package's
// tests that lays out a fake claude install location AND builds or starts a
// binary puts it under keptFixtureDir, never t.TempDir.
func TestFakeCLIInstallFixturesOutliveTheirTest(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	fset := token.NewFileSet()
	for _, f := range files {
		if f == "fake_cli_install_exec_test.go" {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			body := string(src[fset.Position(fn.Body.Pos()).Offset:fset.Position(fn.Body.End()).Offset])
			if !strings.Contains(body, fakeInstallMarker) {
				continue
			}
			execs := false
			for _, m := range execMarkers {
				execs = execs || strings.Contains(body, m)
			}
			if execs && !strings.Contains(body, "keptFixtureDir(t)") {
				missing = append(missing, f+": "+fn.Name.Name)
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("these run a stand-in from a fake claude install location in a t.TempDir that is removed while syspolicyd may still scan it (crashes syspolicyd on macOS); use keptFixtureDir:\n%s", strings.Join(missing, "\n"))
	}
}

// builtStandInCalls build a stand-in binary to a path the caller chooses,
// (startProgramAs) build it and exec it, or (copyExecutable) copy a built one:
// a copy is a new file Gatekeeper scans too (E-110 AFFECTED 12-02: a GK kill of
// the copy in TestIdentityCopyOutsideInstallLocationsIsNotIdentified, 04:05:12Z).
var builtStandInCalls = []string{"buildSleeper(", "buildLastArgSleeper(", "startProgramAs(", "copyExecutable("}

// builtStandInHelpers take the binary's path from their caller, so the guard
// checks their callers instead.
var builtStandInHelpers = map[string]bool{"buildSleeper": true, "buildLastArgSleeper": true, "startProgramAs": true, "copyExecutable": true, "placeStandIn": true}

// TestBuiltStandInsOutliveTheirTest (E-110): every built stand-in a test execs
// is unsigned and freshly built, so Gatekeeper scans it, whatever its name or
// location; removed with t.TempDir while syspolicyd still scans it, it crashes
// syspolicyd (FIX-FERN-55 AFFECTED 12-01: ryshbuildjob, 22:24:02Z). So every
// function that builds one puts it under keptFixtureDir, and uses no t.TempDir
// it could land in.
func TestBuiltStandInsOutliveTheirTest(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	fset := token.NewFileSet()
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || builtStandInHelpers[fn.Name.Name] {
				continue
			}
			body := string(src[fset.Position(fn.Body.Pos()).Offset:fset.Position(fn.Body.End()).Offset])
			builds := false
			for _, c := range builtStandInCalls {
				builds = builds || strings.Contains(body, c)
			}
			if builds && (!strings.Contains(body, "keptFixtureDir(t)") || strings.Contains(body, "t.TempDir()")) {
				missing = append(missing, f+": "+fn.Name.Name)
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("these build a stand-in binary outside keptFixtureDir (or next to a t.TempDir), where it is removed while syspolicyd may still scan it (crashes syspolicyd on macOS):\n%s", strings.Join(missing, "\n"))
	}
}

// TestStartedStandInsAreCheckedAlive (GK-ACTORS): every function that builds
// a stand-in and starts it itself checks it is still running before it stops
// it (standInGone, or stopOwnChild, which does), so a stand-in Gatekeeper
// killed fails its test instead of answering for it.
func TestStartedStandInsAreCheckedAlive(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	fset := token.NewFileSet()
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || builtStandInHelpers[fn.Name.Name] {
				continue
			}
			body := string(src[fset.Position(fn.Body.Pos()).Offset:fset.Position(fn.Body.End()).Offset])
			builds := false
			for _, c := range builtStandInCalls {
				builds = builds || strings.Contains(body, c)
			}
			if builds && strings.Contains(body, ".Start()") &&
				!strings.Contains(body, "standInGone(") && !strings.Contains(body, "stopOwnChild(") {
				missing = append(missing, f+": "+fn.Name.Name)
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("these start a stand-in and stop it without checking it was still running (a Gatekeeper kill would pass their checks):\n%s", strings.Join(missing, "\n"))
	}
}
