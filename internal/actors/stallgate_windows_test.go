// SPDX-License-Identifier: Apache-2.0

//go:build windows

package actors

import "io"

// childNeverRan has no probe on windows: never a skip.
func childNeverRan(pid int) (never bool, etime string) { return false, "" }

func neverStarted(pid int, marker string) bool { return false }

func neverLogged(pid int, log string) bool { return false }

func execCleanStalled(pgid int, testBin, marker string) (bool, string) { return false, "" }

func stalledDescendant(pid int) (int, struct{ AgeText string }, bool) {
	return 0, struct{ AgeText string }{}, false
}

func dumpWaitState(w io.Writer) {}
