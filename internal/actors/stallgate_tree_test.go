// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// withProcs feeds the process seams for the rest of the test.
func withProcs(t *testing.T, procs map[int]procInfo, children map[int][]int, group map[int][]int) {
	t.Helper()
	or, oc, og := readProc, childPIDs, groupPIDs
	readProc = func(pid int) procInfo { return procs[pid] }
	childPIDs = func(pid int) []int { return children[pid] }
	groupPIDs = func(pgid int) []int { return group[pgid] }
	t.Cleanup(func() { readProc, childPIDs, groupPIDs = or, oc, og })
}

var (
	ranMain   = procInfo{Alive: true, CPU: 1.5, Age: 60, AgeText: "01:00", Exe: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	stuckOld  = procInfo{Alive: true, CPU: 0, Age: 45, AgeText: "00:45", Exe: "/x/Google Chrome Helper"}
	stuckNew  = procInfo{Alive: true, CPU: 0, Age: 2, AgeText: "00:02", Exe: "/x/Google Chrome Helper"}
	ranHelper = procInfo{Alive: true, CPU: 0.01, Age: 45, AgeText: "00:45", Exe: "/x/Google Chrome Helper"}
)

// cli-core LT-TO3 condition 2: a descendant counts only when it never ran AND
// is at least 30 s old; the SKIP names it.
func TestStallVerdictWalksTheDescendants(t *testing.T) {
	for _, c := range []struct {
		name  string
		child procInfo
		skip  bool
	}{
		{"an old helper that never ran", stuckOld, true},
		{"a helper spawned a moment ago, next to a hung main", stuckNew, false},
		{"a helper that used CPU", ranHelper, false},
		{"a dead helper", procInfo{}, false},
	} {
		withProcs(t, map[int]procInfo{100: ranMain, 101: c.child}, map[int][]int{100: {101}}, nil)
		skip, why := stallVerdict(100)
		if skip != c.skip {
			t.Errorf("%s: skip=%v (%s), want %v", c.name, skip, why, c.skip)
		}
		if skip && !strings.Contains(why, "pid 101") {
			t.Errorf("%s: the SKIP does not name the helper: %s", c.name, why)
		}
	}
	// A grandchild counts too.
	withProcs(t, map[int]procInfo{100: ranMain, 101: ranHelper, 102: stuckOld}, map[int][]int{100: {101}, 101: {102}}, nil)
	if skip, why := stallVerdict(100); !skip || !strings.Contains(why, "pid 102") {
		t.Errorf("grandchild: %v %s", skip, why)
	}
}

// cli-core LT-TO3 condition 1: SKIP only for a live process of the test binary
// that wrote no marker; a dead child, a marker, or a shell hung elsewhere FAIL.
func TestExecCleanStallNeedsALiveTestBinaryWithoutAMarker(t *testing.T) {
	const bin = "/tmp/go-build/actors.test"
	marker := filepath.Join(t.TempDir(), "started")
	sh := procInfo{Alive: true, Exe: "/bin/sh"}
	live := procInfo{Alive: true, Exe: bin}
	for _, c := range []struct {
		name   string
		procs  map[int]procInfo
		marker bool
		stall  bool
	}{
		{"a live test binary, no marker", map[int]procInfo{200: sh, 201: live}, false, true},
		{"a live test binary that wrote its marker", map[int]procInfo{200: sh, 201: live}, true, false},
		{"the test binary is dead", map[int]procInfo{200: sh, 201: {Exe: bin}}, false, false},
		{"a zombie test binary", map[int]procInfo{200: sh, 201: {Alive: true, Zombie: true, Exe: bin}}, false, false},
		{"only the shell (hung elsewhere)", map[int]procInfo{200: sh}, false, false},
		{"another program", map[int]procInfo{200: sh, 201: {Alive: true, Exe: "/usr/bin/cat"}}, false, false},
		{"the line's cat stuck in its exec", map[int]procInfo{200: sh, 201: {Alive: true, Age: 45, AgeText: "45s", Exe: "/bin/cat"}}, false, true},
		{"a cat that ran", map[int]procInfo{200: sh, 201: {Alive: true, CPU: 0.02, Age: 45, Exe: "/bin/cat"}}, false, false},
		{"a stuck cat, but exec-clean wrote its marker", map[int]procInfo{200: sh, 201: {Alive: true, Age: 45, Exe: "/bin/cat"}}, true, false},
		{"only the shell, old and idle", map[int]procInfo{200: {Alive: true, Age: 200, Exe: "/bin/sh"}}, false, false},
	} {
		os.Remove(marker)
		if c.marker {
			os.WriteFile(marker, nil, 0o600)
		}
		var pids []int
		for p := range c.procs {
			pids = append(pids, p)
		}
		withProcs(t, c.procs, nil, map[int][]int{200: pids})
		stall, why := execCleanStalled(200, bin, marker)
		if stall != c.stall {
			t.Errorf("%s: stall=%v (%s), want %v", c.name, stall, why, c.stall)
		}
		if stall && (!strings.Contains(why, "pid 201") || !strings.Contains(why, "NOT a pass")) {
			t.Errorf("%s: %s", c.name, why)
		}
	}
}

// The stand-in writes its marker for real, before anything else.
func TestTheExecCleanStandInWritesItsMarker(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	cmd := exec.Command(os.Args[0], "exec-clean", "--", "/usr/bin/true")
	cmd.Env = append(os.Environ(), execCleanStartedEnv+"="+marker)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("exec-clean stand-in: %v %s", err, out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("no marker: %v", err)
	}
}

// A real shell hang (no test binary in the group) is never a stall.
func TestRunShellLineGatedCallsAShellHangNoStall(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	timedOut, stall := runShellLineGated(shPath, "sleep 30", os.Environ(), time.Second, filepath.Join(t.TempDir(), "m"))
	if !timedOut || stall != "" {
		t.Fatalf("timedOut=%v stall=%q, want a timeout and no stall", timedOut, stall)
	}

}

// cli-core (cli-batch-2 AFFECTED): with a marker, the kill-time evidence is a
// live child whose first line never wrote it; a written marker, a dead child
// or a zombie leave none, so the test FAILs.
func TestAtKillWithAMarkerSkipsOnlyALiveChildWithoutIt(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "pid")
	for _, c := range []struct {
		name   string
		in     procInfo
		marker bool
		skip   bool
	}{
		{"alive, no marker", procInfo{Alive: true, CPU: 0.5}, false, true},
		{"alive, marker written", procInfo{Alive: true, CPU: 0}, true, false},
		{"dead, no marker", procInfo{}, false, false},
		{"zombie, no marker", procInfo{Alive: true, Zombie: true}, false, false},
	} {
		os.Remove(marker)
		if c.marker {
			os.WriteFile(marker, nil, 0o600)
		}
		withProcs(t, map[int]procInfo{500: c.in}, nil, nil)
		w := &childWatch{marker: marker}
		w.atKill(500)
		why := w.killedWhy()
		if (why != "") != c.skip {
			t.Errorf("%s: evidence %q, want skip=%v", c.name, why, c.skip)
		}
		if c.skip && (!strings.Contains(why, "pid 500") || !strings.Contains(why, "NOT a pass")) {
			t.Errorf("%s: %s", c.name, why)
		}
	}
}

// With a pidLog, a run is started only when its own pid was logged: the first
// run of a fake ffmpeg logging does not cover a second run that stalled.
func TestAtKillWithAPidLogNeedsTheChildsOwnPid(t *testing.T) {
	log := filepath.Join(t.TempDir(), "starts.log")
	for _, c := range []struct {
		name   string
		logged string
		in     procInfo
		skip   bool
	}{
		{"alive, nothing logged", "", procInfo{Alive: true, CPU: 0.5}, true},
		{"alive, only an earlier run logged", "499\n", procInfo{Alive: true}, true},
		{"alive, its pid logged", "499\n500\n", procInfo{Alive: true}, false},
		{"dead, nothing logged", "", procInfo{}, false},
		{"zombie, nothing logged", "", procInfo{Alive: true, Zombie: true}, false},
	} {
		os.WriteFile(log, []byte(c.logged), 0o600)
		withProcs(t, map[int]procInfo{500: c.in}, nil, nil)
		w := &childWatch{pidLog: log}
		w.atKill(500)
		if why := w.killedWhy(); (why != "") != c.skip {
			t.Errorf("%s: evidence %q, want skip=%v", c.name, why, c.skip)
		}
	}
}

// cli-core: every fake-ffmpeg test gets the 60 s bound and the kill hook, and
// the fake's first line logs its pid.
func TestFakeFFmpegTestsAreBoundedAndWatched(t *testing.T) {
	fakeFFmpeg(t, fakeWritesOutput)
	if ffmpegTimeout != fakeFFmpegTimeout || fakeFFmpegTimeout > time.Minute {
		t.Errorf("ffmpegTimeout = %v under a fake, want %v", ffmpegTimeout, fakeFFmpegTimeout)
	}
	r := newEncodeTestRecorder(t)
	if r.onTimeout == nil || encodeWatch(r) == nil {
		t.Fatal("the recorder has no kill hook")
	}
	var w childWatch
	r.onEncode = w.set
	if err := encodeGated(t, r); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(fakeFFmpegStarts)
	if !strings.Contains(string(b), strconv.Itoa(w.get())) || w.get() == 0 {
		t.Errorf("starts log %q lacks the fake's pid %d", b, w.get())
	}
}

// No child (pid 0) is never a stall: since LT-TO5 the probes really list pid
// 0's children (launchd and the whole host), and a stuck helper anywhere on
// the machine must not make a test skip (AFFECTED 5442a507..4115e745).
func TestNoChildNeverWalksTheHost(t *testing.T) {
	// pid 0's children are launchd (1); launchd's are the whole host. A
	// helper stuck anywhere under them must not count.
	withProcs(t, map[int]procInfo{1: ranMain, 101: stuckOld}, map[int][]int{0: {1, 101}, 1: {101}}, map[int][]int{0: {1, 101}, 1: {1, 101}})
	marker := filepath.Join(t.TempDir(), "m")
	for _, pid := range []int{-1, 0, 1} {
		if skip, why := stallVerdict(pid); skip {
			t.Errorf("stallVerdict(%d) skipped: %s", pid, why)
		}
		if never, _ := childNeverRan(pid); never {
			t.Errorf("childNeverRan(%d) = true", pid)
		}
		if _, _, ok := stalledDescendant(pid); ok {
			t.Errorf("stalledDescendant(%d) found one", pid)
		}
		if stall, why := execCleanStalled(pid, "/tmp/go-build/actors.test", marker); stall {
			t.Errorf("execCleanStalled(%d) found a stall: %s", pid, why)
		}
		if neverStarted(pid, marker) || neverLogged(pid, marker) {
			t.Errorf("the marker rules called pid %d unstarted", pid)
		}
		w := &childWatch{}
		w.atKill(pid)
		if why := w.killedWhy(); why != "" {
			t.Errorf("atKill(%d) left evidence: %s", pid, why)
		}
	}
	// A watch that never saw a child does not skip a real failure.
	var none childWatch
	var sub *testing.T
	t.Run("no child", func(st *testing.T) {
		sub = st
		if skip, _ := stallVerdict(none.get()); skip {
			st.Skip("skipped")
		}
	})
	if sub.Skipped() {
		t.Error("a watch with no child skipped")
	}
	if got := kernelPIDs(0, false); len(got) != 0 {
		t.Errorf("kernelPIDs(0) = %v, want none", got)
	}
	if got := kernelPIDs(-1, true); len(got) != 0 {
		t.Errorf("kernelPIDs(-1, group) = %v, want none", got)
	}
}
