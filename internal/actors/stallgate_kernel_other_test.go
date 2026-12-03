// SPDX-License-Identifier: Apache-2.0

//go:build !windows && !darwin && !linux

package actors

// No kernel probe here: nothing reads as alive, so nothing is ever a skip.
func kernelProc(pid int) (procInfo, bool) { return procInfo{}, false }

func kernelPIDs(id int, group bool) []int { return nil }
