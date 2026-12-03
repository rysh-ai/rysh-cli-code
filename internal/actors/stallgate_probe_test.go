// SPDX-License-Identifier: Apache-2.0

//go:build darwin || linux

package actors

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// LT-TO5: the probes read the kernel, so a host exec stall cannot stall them.
func TestKernelProcReadsAProcess(t *testing.T) {
	sleeper := exec.Command("/bin/sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _, _ = sleeper.Process.Wait() }()
	time.Sleep(1200 * time.Millisecond)
	in, ok := kernelProc(sleeper.Process.Pid)
	if !ok || !in.Alive || in.Zombie {
		t.Fatalf("sleeper: %+v ok=%v, want alive", in, ok)
	}
	if in.Age < 1 || in.Age > 120 || in.AgeText == "" {
		t.Errorf("sleeper age %v (%q), want about a second", in.Age, in.AgeText)
	}
	if filepath.Base(in.Exe) != "sleep" {
		t.Errorf("sleeper exe %q", in.Exe)
	}
	if in.CPU < 0 || in.CPU > 0.5 {
		t.Errorf("sleeper cpu %v", in.CPU)
	}

	spinner := exec.Command("/bin/sh", "-c", "while :; do :; done")
	if err := spinner.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = spinner.Process.Kill(); _, _ = spinner.Process.Wait() }()
	for deadline := time.Now().Add(slowHostWait); ; {
		if in, _ := kernelProc(spinner.Process.Pid); in.CPU >= 0.2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the kernel never showed the spinner using 0.2 s of CPU")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Agree with ps on the order of magnitude (its own check, not the probe).
	if ps, in := cpuSeconds(spinner.Process.Pid), func() procInfo { i, _ := kernelProc(spinner.Process.Pid); return i }(); ps > 0 && (in.CPU < ps/3 || in.CPU > ps*3+1) {
		t.Errorf("kernel cpu %v vs ps %v", in.CPU, ps)
	}

	zombie := exec.Command("/usr/bin/true")
	if err := zombie.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if in, ok := kernelProc(zombie.Process.Pid); !ok || !in.Zombie || neverRan(in) {
		t.Errorf("an exited, unreaped child: %+v", in)
	}
	_, _ = zombie.Process.Wait()
	if in, _ := kernelProc(zombie.Process.Pid); in.Alive {
		t.Errorf("a reaped child is alive: %+v", in)
	}
	if in, _ := kernelProc(0); in.Alive {
		t.Error("pid 0 read as a live child")
	}
}

func TestKernelPIDsFindsChildrenAndGroups(t *testing.T) {
	child := exec.Command("/bin/sleep", "30")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill(); _, _ = child.Process.Wait() }()
	pid := child.Process.Pid
	if got := kernelPIDs(os.Getpid(), false); !slices.Contains(got, pid) {
		t.Errorf("children of the test %v lack %d", got, pid)
	}
	if got := kernelPIDs(pid, true); !slices.Equal(got, []int{pid}) {
		t.Errorf("group %d = %v, want only itself", pid, got)
	}
	if got := kernelPIDs(pid, false); len(got) != 0 {
		t.Errorf("sleep has children %v", got)
	}
	// The seams default to these probes, each the right way round.
	if got := groupPIDs(pid); !slices.Equal(got, []int{pid}) {
		t.Errorf("groupPIDs(%d) = %v, want only itself", pid, got)
	}
	if got := childPIDs(os.Getpid()); !slices.Contains(got, pid) {
		t.Errorf("childPIDs(test) = %v lacks %d", got, pid)
	}
}

// The probes start no process: the files they live in import no os/exec.
func TestTheStallProbesDoNotExec(t *testing.T) {
	for _, f := range []string{"stallgate_unix_test.go", "stallgate_kernel_darwin_test.go", "stallgate_kernel_linux_test.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `"os/exec"`) {
			t.Errorf("%s imports os/exec: a probe that execs stalls with the host", f)
		}
	}
}

// Without the mapping, the CPU threshold carries the evidence: 5 ms, under
// the 20 ms cli-core measured for a blocked ffmpeg that ran.
func TestNeverRanThresholdIsFiveMilliseconds(t *testing.T) {
	for _, c := range []struct {
		in   procInfo
		want bool
	}{
		{procInfo{Alive: true, CPU: 0.004, Age: 40, AgeText: "40s"}, true},
		{procInfo{Alive: true, CPU: 0.006, Age: 40, AgeText: "40s"}, false},
		{procInfo{Alive: true, CPU: 0.020, Age: 40, AgeText: "40s"}, false},
		{procInfo{Alive: true, Zombie: true, Age: 40, AgeText: "40s"}, false},
		{procInfo{}, false},
	} {
		withProcs(t, map[int]procInfo{300: c.in}, nil, nil)
		if never, etime := childNeverRan(300); never != c.want || (never && etime != "40s") {
			t.Errorf("%+v: never=%v %q, want %v", c.in, never, etime, c.want)
		}
	}
}

// Evidence taken when the launcher killed the child still decides the test
// after the child is gone.
func TestFailOrSkipStalledUsesTheKillTimeEvidence(t *testing.T) {
	withProcs(t, map[int]procInfo{400: {Alive: true, CPU: 0, Age: 45, AgeText: "45s", Exe: "/x/ffmpeg"}}, nil, nil)
	var w childWatch
	w.set(400)
	w.atKill(400)
	withProcs(t, map[int]procInfo{}, nil, nil) // killed and reaped since
	var sub *testing.T
	t.Run("stalled", func(st *testing.T) {
		sub = st
		failOrSkipStalled(st, &w, "the wait ran out")
	})
	if !sub.Skipped() {
		t.Error("a child that never ran when it was killed did not skip")
	}

	var ran childWatch
	withProcs(t, map[int]procInfo{401: {Alive: true, CPU: 0.3, Age: 45, AgeText: "45s"}}, nil, nil)
	ran.atKill(401)
	if why := ran.killedWhy(); why != "" {
		t.Errorf("a child that ran left kill-time evidence: %s", why)
	}
}

// runFFmpeg tells onTimeout the pid of a timed-out ffmpeg while it is alive.
func TestEncodeTimeoutCallsOnTimeoutBeforeTheKill(t *testing.T) {
	fakeFFmpeg(t, "exec /bin/sleep 30")
	old := ffmpegTimeout
	ffmpegTimeout = time.Second
	t.Cleanup(func() { ffmpegTimeout = old })
	r := newEncodeTestRecorder(t)
	var started childWatch
	r.onEncode = started.set
	var atKill int
	var alive bool
	r.onTimeout = func(pid int) { // alive and not yet a zombie: before the kill
		atKill = pid
		in, ok := kernelProc(pid)
		alive = ok && in.Alive && !in.Zombie
	}
	if err := r.encode(); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("encode = %v, want a timeout", err)
	}
	if atKill == 0 || atKill != started.get() || !alive {
		t.Errorf("onTimeout saw pid %d alive=%v, ffmpeg was %d", atKill, alive, started.get())
	}
}
