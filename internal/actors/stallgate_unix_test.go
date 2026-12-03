// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// neverRanCPU is the CPU time under which a child counts as never having run
// its own code. LT-TO5 dropped the mapping check (it needed lsof, which
// stalls with the host), so the threshold carries the evidence: 5 ms, under
// the 20 ms cli-core measured for a blocked ffmpeg that had loaded its
// libraries.
const neverRanCPU = 0.005

// childNeverRan reports whether pid is alive, not a zombie and has used
// almost no CPU, with its age as evidence. Anything it cannot read counts as
// "ran": the gate only ever skips on positive evidence.
func childNeverRan(pid int) (never bool, etime string) {
	if noChild(pid) {
		return false, ""
	}
	if in := readProc(pid); neverRan(in) {
		return true, in.AgeText
	}
	return false, ""
}

// procInfo is what the stall gate reads about one process (LT-TO3).
type procInfo struct {
	Alive, Zombie bool
	CPU, Age      float64 // seconds
	AgeText, Exe  string
}

// readProc, childPIDs and groupPIDs are seams: the unit tests feed them. In
// a run they read the kernel and start no process (LT-TO5: every new exec
// stalls during a host exec stall, the old ps/lsof/pgrep probes included).
var (
	readProc  = realReadProc
	childPIDs = func(pid int) []int { return kernelPIDs(pid, false) }
	groupPIDs = func(pgid int) []int { return kernelPIDs(pgid, true) }
)

// realReadProc: anything unreadable leaves it not Alive (= ran, never a skip).
func realReadProc(pid int) procInfo {
	if in, ok := kernelProc(pid); ok {
		return in
	}
	return procInfo{}
}

// ageText prints an age as the evidence line shows it ("1m5s").
func ageText(sec float64) string {
	return (time.Duration(sec * float64(time.Second))).Round(time.Second).String()
}

// neverStarted (cli-core, cli-batch-2 AFFECTED): pid is alive, not a zombie,
// and the marker its script's first line writes is not there, so it never
// reached that line.
func neverStarted(pid int, marker string) bool {
	_, err := os.Stat(marker)
	return liveUnstarted(pid, err == nil)
}

// neverLogged: pid is alive, not a zombie, and not in the log its script's
// first line appends its own pid to (one line per run, so a second run of
// the same fake is told apart from the first).
func neverLogged(pid int, log string) bool {
	b, _ := os.ReadFile(log)
	return liveUnstarted(pid, slices.Contains(strings.Fields(string(b)), strconv.Itoa(pid)))
}

func liveUnstarted(pid int, started bool) bool {
	if started || noChild(pid) {
		return false
	}
	in := readProc(pid)
	return in.Alive && !in.Zombie
}

// noChild: pid 0 (a watch that saw no child) and 1 (launchd, init) are never
// a test's child. Since LT-TO5 the probes really list their children, the
// whole host, so a stuck process anywhere would otherwise count.
func noChild(pid int) bool { return pid <= 1 }

// neverRan: alive, not a zombie, almost no CPU.
func neverRan(in procInfo) bool {
	return in.Alive && !in.Zombie && in.CPU < neverRanCPU
}

// stalledHelperAge is how old a descendant that never ran must be to count
// (cli-core LT-TO3): a helper spawned a moment ago looks the same.
const stalledHelperAge = 30.0

// stalledDescendant finds a descendant of pid (depth 4, at most 64) that never
// ran and is at least stalledHelperAge old.
func stalledDescendant(pid int) (int, procInfo, bool) {
	if noChild(pid) {
		return 0, procInfo{}, false
	}
	level, seen := []int{pid}, 0
	for depth := 0; depth < 4 && len(level) > 0; depth++ {
		var next []int
		for _, p := range level {
			for _, c := range childPIDs(p) {
				if seen++; seen > 64 {
					return 0, procInfo{}, false
				}
				if in := readProc(c); neverRan(in) && in.Age >= stalledHelperAge {
					return c, in, true
				}
				next = append(next, c)
			}
		}
		level = next
	}
	return 0, procInfo{}, false
}

// execCleanStalled: a live process of the test binary in the line's process
// group that never wrote its marker was started and never reached TestMain
// (cli-core LT-TO3). No such process, a marker, a dead child: no stall.
func execCleanStalled(pgid int, testBin, marker string) (bool, string) {
	if testBin == "" || marker == "" || noChild(pgid) {
		return false, ""
	}
	if _, err := os.Stat(marker); err == nil {
		return false, ""
	}
	group := groupPIDs(pgid)
	for _, p := range group {
		if in := readProc(p); in.Alive && !in.Zombie && sameFile(in.Exe, testBin) {
			return true, fmt.Sprintf("SKIP (host exec stall, NOT a pass): pid %d (%s) alive %s and never reached its first statement (no marker)", p, filepath.Base(in.Exe), in.AgeText)
		}
	}
	// cli-core (cli-batch-2 AFFECTED): the line never reached exec-clean
	// because a program it started on the way (the prompt's cat) never ran:
	// alive, no CPU, at least stalledHelperAge old, never the shell itself.
	for _, p := range group {
		if p == pgid {
			continue
		}
		if in := readProc(p); neverRan(in) && in.Age >= stalledHelperAge {
			return true, fmt.Sprintf("SKIP (host exec stall, NOT a pass): pid %d (%s), started by the line, alive %s with no CPU time; the line never reached exec-clean (no marker)", p, filepath.Base(in.Exe), in.AgeText)
		}
	}
	return false, ""
}

func sameFile(a, b string) bool {
	if a == b {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// dumpWaitState writes what a timed-out test was waiting on (LT-TO4): every
// goroutine's stack (capped) and the test process's tree, one line per pid
// with state, CPU, age and executable.
func dumpWaitState(w io.Writer) {
	buf := make([]byte, 64<<10)
	n := runtime.Stack(buf, true)
	fmt.Fprintf(w, "--- goroutines (%d bytes%s) ---\n%s\n", n, map[bool]string{true: ", cut at 64 KiB"}[n == len(buf)], buf[:n])
	fmt.Fprintln(w, "--- process tree under the test ---")
	level, seen := []int{os.Getpid()}, 0
	for depth := 0; depth < 6 && len(level) > 0; depth++ {
		var next []int
		for _, p := range level {
			for _, c := range childPIDs(p) {
				if seen++; seen > 128 {
					fmt.Fprintln(w, "(more than 128 processes; cut)")
					return
				}
				in := readProc(c)
				fmt.Fprintf(w, "%spid %d parent %d alive=%v zombie=%v cpu=%.3fs age=%s exe=%s\n",
					strings.Repeat("  ", depth), c, p, in.Alive, in.Zombie, in.CPU, in.AgeText, in.Exe)
				next = append(next, c)
			}
		}
		level = next
	}
	if seen == 0 {
		fmt.Fprintln(w, "(no child processes)")
	}
}
