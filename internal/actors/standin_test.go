// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// GK-ACTORS (sprint 0.2.25): the identity and process-name tests start
// stand-in binaries. A freshly built one is a new unsigned image to macOS, so
// Gatekeeper/XProtect scans it, and three internal/actors runs on 12-03 saw
// 9-10 of them killed ("Gatekeeper rejection") with a syspolicyd crash in the
// same second. The tests still passed: a negative check ("not identified") on
// a dead pid passes. So a stand-in is gone-checked before its test stops it
// (standInGone), and every stand-in is this test binary itself (runStandIn),
// an image macOS has already let run.

// standInAction is what TestMain does with this process (standInFor).
type standInAction int

const (
	runTests      standInAction = iota // the go test run
	standInSleep                       // a stand-in: sleep, exit 0
	standInRefuse                      // a stand-in with no seconds: exit 2
)

// standInFor decides from args (os.Args) whether this process is the test run
// or a stand-in: go test always passes -test.* flags, a stand-in never does.
// A stand-in sleeps for its LAST argument's seconds; without them it exits 2.
func standInFor(args []string) (standInAction, int) {
	for _, a := range args[1:] {
		if strings.HasPrefix(a, "-test.") {
			return runTests, 0
		}
	}
	// No -test.* argument: a stand-in, never the test run (15388 MED-1).
	if len(args) < 2 {
		return standInRefuse, 0
	}
	n, err := strconv.Atoi(args[len(args)-1])
	if err != nil {
		return standInRefuse, 0
	}
	return standInSleep, n
}

// runStandIn exits this process if it is a stand-in (standInFor), so a
// stand-in can never run the tests again.
func runStandIn() {
	switch act, n := standInFor(os.Args); act {
	case standInSleep:
		time.Sleep(time.Duration(n) * time.Second)
		os.Exit(0)
	case standInRefuse:
		fmt.Fprintf(os.Stderr, "actors stand-in: %q has no -test.* flag and no seconds as its last argument\n", os.Args)
		os.Exit(2)
	}
}

// standInGone returns an error when pid no longer runs exe: it exited or was
// killed before the test stopped it, so any check made on that pid proved
// nothing. The child is not yet reaped, so its pid cannot have been reused.
func standInGone(pid int, exe string) error {
	want, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return fmt.Errorf("stand-in %s: %v", filepath.Base(exe), err)
	}
	if got := processRealExe(pid); got != want {
		return fmt.Errorf("stand-in %s (pid %d) was gone before its test stopped it (real executable %q): "+
			"exited or killed by something else (on macOS: Gatekeeper/XProtect), so the test's checks on it prove nothing",
			filepath.Base(exe), pid, got)
	}
	return nil
}
