// SPDX-License-Identifier: Apache-2.0

//go:build darwin

package actors

import (
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// LT-TO5: the darwin probes read the kernel (sysctl kern.proc, the proc_info
// syscall), so they start no process and a host exec stall cannot stall them.

const (
	procInfoCallPIDInfo = 2  // PROC_INFO_CALL_PIDINFO
	procPIDTaskInfo     = 4  // PROC_PIDTASKINFO: struct proc_taskinfo
	procPIDPathInfo     = 11 // PROC_PIDPATHINFO: the executable path
	sZomb               = 5  // SZOMB in p_stat
)

// procTaskInfo is struct proc_taskinfo (sys/proc_info.h).
type procTaskInfo struct {
	VirtualSize, ResidentSize, TotalUser, TotalSystem, ThreadsUser, ThreadsSystem uint64
	Policy, Faults, Pageins, CowFaults, MessagesSent, MessagesReceived            int32
	SyscallsMach, SyscallsUnix, Csw, Threadnum, Numrunning, Priority              int32
}

func procInfo6(pid, flavor int, buf unsafe.Pointer, size int) (int, bool) {
	//nolint:staticcheck // SA1019: proc_info has no libSystem wrapper in x/sys, and libproc needs cgo; test-only probe
	r, _, e := unix.Syscall6(unix.SYS_PROC_INFO, procInfoCallPIDInfo, uintptr(pid), uintptr(flavor), 0, uintptr(buf), uintptr(size))
	return int(r), e == 0
}

// kernelProc reads pid: state and start from kern.proc.pid, CPU (user+system,
// Mach time over hw.tbfrequency) and the executable from proc_info. ok=false
// when the kernel has no such process or will not say.
func kernelProc(pid int) (procInfo, bool) {
	if pid <= 0 {
		return procInfo{}, false
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(k.Proc.P_pid) != pid {
		return procInfo{}, false
	}
	start := time.Unix(k.Proc.P_starttime.Sec, int64(k.Proc.P_starttime.Usec)*1000)
	in := procInfo{Alive: true, Zombie: k.Proc.P_stat == sZomb, Age: time.Since(start).Seconds()}
	in.AgeText = ageText(in.Age)
	if in.Zombie {
		return in, true
	}
	var ti procTaskInfo
	if n, ok := procInfo6(pid, procPIDTaskInfo, unsafe.Pointer(&ti), int(unsafe.Sizeof(ti))); !ok || n != int(unsafe.Sizeof(ti)) {
		return procInfo{}, false
	}
	freq, err := unix.SysctlUint64("hw.tbfrequency")
	if err != nil || freq == 0 {
		return procInfo{}, false
	}
	in.CPU = float64(ti.TotalUser+ti.TotalSystem) / float64(freq)
	path := make([]byte, 4096) // PROC_PIDPATHINFO_MAXSIZE
	// The kernel answers 0 here, not a length: the path ends at its NUL, as
	// libproc's proc_pidpath reads it.
	if _, ok := procInfo6(pid, procPIDPathInfo, unsafe.Pointer(&path[0]), len(path)); ok {
		if i := indexZero(path); i > 0 {
			in.Exe = string(path[:i])
		}
	}
	return in, true
}

// kernelPIDs lists the processes whose parent (group=false) or process group
// (group=true) is id, from kern.proc.all.
func kernelPIDs(id int, group bool) []int {
	if id <= 0 {
		return nil
	}
	all, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil
	}
	var pids []int
	for _, k := range all {
		of := k.Eproc.Ppid
		if group {
			of = k.Eproc.Pgid
		}
		if int(of) == id && k.Proc.P_pid > 0 {
			pids = append(pids, int(k.Proc.P_pid))
		}
	}
	return pids
}

func indexZero(b []byte) int {
	for i, c := range b {
		if c == 0 {
			return i
		}
	}
	return -1
}
