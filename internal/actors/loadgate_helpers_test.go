// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// failOrSkipUnderLoad ends a test whose real-world wait ran out (a Chromium
// cold start, an exec of the test binary). On a busy machine (load1 at least
// half the CPU count; AFFECTED runs also sit under taskpolicy -b) it SKIPS
// with a line that says so: such a run is not evidence either way, and a skip
// is not a pass. Otherwise it fails as before, with the load in the message.
func failOrSkipUnderLoad(t *testing.T, format string, args ...any) {
	t.Helper()
	load, ok := machineLoad1()
	cpus := runtime.NumCPU()
	msg := fmt.Sprintf(format, args...)
	if loadGated(load, ok, cpus) {
		t.Skipf("SKIP (load-gated, NOT a pass): load1 %.1f on %d CPUs; re-run alone to judge: %s", load, cpus, msg)
	}
	if ok {
		msg += fmt.Sprintf(" (load1 %.1f on %d CPUs)", load, cpus)
	}
	t.Fatal(msg)
}

// loadGated: a known load of at least half the CPU count.
func loadGated(load float64, ok bool, cpus int) bool {
	return ok && cpus > 0 && load >= float64(cpus)/2
}

// machineLoad1 is the 1-minute load average (linux /proc/loadavg, else
// darwin `sysctl -n vm.loadavg`).
func machineLoad1() (float64, bool) {
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		return parseLoad1(string(b))
	}
	out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output()
	if err != nil {
		return 0, false
	}
	return parseLoad1(string(out))
}

// parseLoad1 reads the first number of "{ 1.00 2.00 3.00 }" or
// "1.00 2.00 3.00 1/2 3".
func parseLoad1(s string) (float64, bool) {
	f := strings.Fields(strings.Trim(strings.TrimSpace(s), "{}"))
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
