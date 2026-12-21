// SPDX-License-Identifier: Apache-2.0

package sshtest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// observation is what the harness saw of one remote exec attempt, gathered
// when a test fails (E-109).
type observation struct {
	accepted        bool           // sshd log: the client key was accepted
	session         bool           // sshd log: a session started for a command
	wrapperPIDs     []int          // clean-env wrapper starts, by pid
	running         map[int]string // wrapper pid -> "comm stat cputime", while it still runs
	sysPolicyBefore int            // syspolicyd pid when sshd started (0: none seen)
	sysPolicyAfter  int            // syspolicyd pid at the failure (0: none seen)
}

// parseSSHDLog reads the two login milestones out of sshd's log (LogLevel
// VERBOSE logs "Starting session").
func parseSSHDLog(log string) (accepted, session bool) {
	return strings.Contains(log, "Accepted publickey for "), strings.Contains(log, "Starting session: command for ")
}

// diagnose names how far the remote exec got: the login, the command
// session, the login shell running the clean-env wrapper, and the wrapper's
// exec of the binary. A wrapper pid that still runs with no CPU time has not
// run a line of its own since its exec: on macOS that is the first exec of a
// fresh executable waiting on syspolicyd, which v0.2.24 cli-ci r3/r4 saw
// restarting under it.
func diagnose(o observation) string {
	var b strings.Builder
	switch {
	case !o.accepted:
		b.WriteString("sshd never accepted the client key: the login itself failed")
	case !o.session:
		b.WriteString("sshd accepted the key but started no command session")
	case len(o.wrapperPIDs) == 0:
		b.WriteString("sshd started the command session but the login shell never ran the clean-env wrapper: a login-shell failure, not rysh")
	default:
		fmt.Fprintf(&b, "the clean-env wrapper started %d time(s)", len(o.wrapperPIDs))
		stalled := false
		for _, pid := range o.wrapperPIDs {
			if st, ok := o.running[pid]; ok {
				fmt.Fprintf(&b, "; pid %d still running: %s", pid, st)
				stalled = stalled || noCPUTime(st)
			} else {
				fmt.Fprintf(&b, "; pid %d is gone", pid)
			}
		}
		if stalled {
			b.WriteString("; it has used no CPU since its exec: a stalled first exec of a fresh executable (the host assessing it), not a rysh fault")
		}
	}
	switch {
	case o.sysPolicyBefore == 0 && o.sysPolicyAfter == 0:
	case o.sysPolicyBefore != o.sysPolicyAfter:
		fmt.Fprintf(&b, "; syspolicyd restarted during the test (pid %d -> %d)", o.sysPolicyBefore, o.sysPolicyAfter)
	default:
		fmt.Fprintf(&b, "; syspolicyd pid %d (unchanged)", o.sysPolicyBefore)
	}
	return b.String()
}

// noCPUTime reports whether the cputime field ending st is zero: "0:00.00"
// on macOS, "00:00:00" on Linux.
func noCPUTime(st string) bool {
	f := strings.Fields(st)
	return len(f) > 0 && strings.Trim(f[len(f)-1], "0:.") == ""
}

// observe gathers the observation: the wrapper's pids and, for each one
// still running, its state.
func (s *Server) observe() observation {
	o := observation{sysPolicyBefore: s.sysPolicyStart, sysPolicyAfter: sysPolicyPID(), running: map[int]string{}}
	o.accepted, o.session = parseSSHDLog(s.Log())
	b, _ := os.ReadFile(s.ranFile())
	for _, l := range strings.Fields(string(b)) {
		pid, err := strconv.Atoi(l)
		if err != nil || pid <= 0 {
			continue
		}
		o.wrapperPIDs = append(o.wrapperPIDs, pid)
		if st := procState(pid); st != "" {
			o.running[pid] = st
		}
	}
	return o
}

// psBin is ps by absolute path: never a PATH lookup (15394 LOW).
const psBin = "/bin/ps"

// procState is "comm stat cputime" of a running pid, comm as a base name;
// "" when it is gone. Read only.
func procState(pid int) string {
	out, err := exec.Command(psBin, "-o", "comm=,stat=,time=", "-p", strconv.Itoa(pid)).Output()
	f := strings.Fields(string(out))
	if err != nil || len(f) < 3 {
		return ""
	}
	return strings.Join(append([]string{filepath.Base(strings.Join(f[:len(f)-2], " "))}, f[len(f)-2:]...), " ")
}

// sysPolicyPID is syspolicyd's pid on macOS (0 elsewhere, or when none
// runs), found by its exact executable name. Read only.
func sysPolicyPID() int {
	if runtime.GOOS != "darwin" {
		return 0
	}
	out, err := exec.Command(psBin, "-A", "-o", "pid=,comm=").Output()
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && filepath.Base(f[1]) == "syspolicyd" {
			pid, _ := strconv.Atoi(f[0])
			return pid
		}
	}
	return 0
}
