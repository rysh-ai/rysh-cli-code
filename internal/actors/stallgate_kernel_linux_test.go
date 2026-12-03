// SPDX-License-Identifier: Apache-2.0

//go:build linux

package actors

import (
	"os"
	"strconv"
	"strings"
)

// LT-TO5: the linux probes read /proc, so they start no process and a host
// exec stall cannot stall them.

// procStat is the fields of /proc/<pid>/stat after the command name.
func procStat(pid int) ([]string, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return nil, false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return nil, false
	}
	f := strings.Fields(s[i+1:]) // f[0] is field 3 (state)
	return f, len(f) >= 20
}

// kernelProc reads pid from /proc: state, utime+stime and starttime (USER_HZ
// 100) against /proc/uptime, the executable from /proc/<pid>/exe.
func kernelProc(pid int) (procInfo, bool) {
	if pid <= 0 {
		return procInfo{}, false
	}
	f, ok := procStat(pid)
	if !ok {
		return procInfo{}, false
	}
	u, err1 := strconv.ParseFloat(f[11], 64)
	k, err2 := strconv.ParseFloat(f[12], 64)
	st, err3 := strconv.ParseFloat(f[19], 64)
	up, err4 := os.ReadFile("/proc/uptime")
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return procInfo{}, false
	}
	upf := strings.Fields(string(up))
	if len(upf) == 0 {
		return procInfo{}, false
	}
	uptime, err := strconv.ParseFloat(upf[0], 64)
	if err != nil {
		return procInfo{}, false
	}
	in := procInfo{Alive: true, Zombie: f[0] == "Z" || f[0] == "X", CPU: (u + k) / 100, Age: uptime - st/100}
	in.AgeText = ageText(in.Age)
	in.Exe, _ = os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	return in, true
}

// kernelPIDs lists the processes whose parent (group=false) or process group
// (group=true) is id, by a scan of /proc.
func kernelPIDs(id int, group bool) []int {
	if id <= 0 {
		return nil
	}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	col := 1 // ppid
	if group {
		col = 2 // pgrp
	}
	var pids []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if f, ok := procStat(pid); ok && f[col] == strconv.Itoa(id) {
			pids = append(pids, pid)
		}
	}
	return pids
}
