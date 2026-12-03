// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// cpuSeconds reads a process's CPU time through ps, for the spinner below.
func cpuSeconds(pid int) float64 {
	out, err := exec.Command("ps", "-o", "time=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	return parseCPUTime(strings.TrimSpace(string(out)))
}

// A child that sleeps without using CPU looks like one stuck before its own
// code; one that has burnt CPU ran; a child that is gone, or a zombie, did
// not stall.
func TestChildNeverRanTellsAStalledChildFromOneThatRan(t *testing.T) {
	pinStalled(t, "sleep")
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _, _ = sleeper.Process.Wait() }()
	time.Sleep(300 * time.Millisecond)
	if never, etime := childNeverRan(sleeper.Process.Pid); !never || etime == "" {
		t.Errorf("a sleeping child with no CPU: never=%v etime=%q, want true and its age", never, etime)
	}

	spinner := exec.Command("sh", "-c", "while :; do :; done")
	if err := spinner.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = spinner.Process.Kill(); _, _ = spinner.Process.Wait() }()
	for deadline := time.Now().Add(slowHostWait); cpuSeconds(spinner.Process.Pid) < 0.2; {
		if time.Now().After(deadline) {
			t.Fatal("the spinner never used 0.2 s of CPU")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if never, _ := childNeverRan(spinner.Process.Pid); never {
		t.Error("a child that used CPU was called never-ran")
	}

	zombie := exec.Command("true")
	if err := zombie.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // exited, not yet reaped
	if never, _ := childNeverRan(zombie.Process.Pid); never {
		t.Error("an exited (zombie) child was called never-ran")
	}
	_, _ = zombie.Process.Wait()
	if never, _ := childNeverRan(zombie.Process.Pid); never {
		t.Error("a reaped child was called never-ran")
	}
	if never, _ := childNeverRan(0); never {
		t.Error("no pid was called never-ran")
	}
}

// The verdict a timed-out test acts on: skip only for a child that never ran,
// and say so with its pid.
func TestStallVerdictSkipsOnlyANeverRanChild(t *testing.T) {
	pinStalled(t, "sleep")
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _, _ = sleeper.Process.Wait() }()
	time.Sleep(300 * time.Millisecond)
	skip, why := stallVerdict(sleeper.Process.Pid)
	if !skip || !strings.Contains(why, "host exec stall") || !strings.Contains(why, "NOT a pass") ||
		!strings.Contains(why, strconv.Itoa(sleeper.Process.Pid)) {
		t.Errorf("stallVerdict(sleeper) = %v %q", skip, why)
	}
	if skip, _ := stallVerdict(0); skip {
		t.Error("no child must not skip")
	}
}

func TestParseCPUTime(t *testing.T) {
	for in, want := range map[string]float64{"0:00.00": 0, "0:00.04": 0.04, "1:02.50": 62.5, "1:00:00": 3600, "2-01:00:00": 2*86400 + 3600, "": 0} {
		if got := parseCPUTime(in); got < want-0.001 || got > want+0.001 {
			t.Errorf("parseCPUTime(%q) = %v, want %v", in, got, want)
		}
	}
}

// encode() reports each ffmpeg it starts to the test hook.
func TestEncodeReportsTheFFmpegPid(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	fakeFFmpeg(t, "echo $$ > '"+pidFile+"'\n"+fakeWritesOutput)
	r := newEncodeTestRecorder(t)
	var w childWatch
	r.onEncode = w.set
	if err := encodeGated(t, r); err != nil {
		t.Fatalf("encode: %v", err)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := strconv.Atoi(strings.TrimSpace(string(b))); w.get() != want || want == 0 {
		t.Errorf("hook saw pid %d, ffmpeg was %d", w.get(), want)
	}
}

// The headless browser passes its hook to cdp.Launch.
func TestHeadlessLaunchReportsTheBrowserPid(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	stub := filepath.Join(dir, "chromium")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho $$ > '"+pidFile+"'\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	profileDir, err := os.MkdirTemp("", "rysh-stallgate-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(profileDir) }()
	hb := NewHeadlessBrowserActor("stallpane", "e2e", "about:blank", profileDir, nil, nil)
	hb.binPath = stub
	hb.launchWaits = []time.Duration{2 * time.Second}
	var w childWatch
	killed := &childWatch{marker: pidFile}
	hb.onLaunch = w.set
	hb.onLaunchTimeout = func(pid int) { // LT-TO5: the kill-time hook reaches cdp too
		killed.set(pid)
		killed.atKill(pid)
	}
	if _, err := hb.launch(0, nil); err == nil {
		t.Fatal("a stub that never prints DevTools launched")
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		skipIfKilledUnstarted(t, killed)
		t.Fatalf("the stub never ran: %v", err)
	}
	if want, _ := strconv.Atoi(strings.TrimSpace(string(b))); w.get() != want || want == 0 {
		t.Errorf("hook saw pid %d, the browser was %d", w.get(), want)
	}
	if killed.get() != w.get() {
		t.Errorf("the timeout hook saw pid %d, the browser was %d", killed.get(), w.get())
	}
}

// A wait that runs out on a child that never ran SKIPS, saying so.
func TestFailOrSkipStalledSkipsANeverRanChild(t *testing.T) {
	pinStalled(t, "sleep")
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _, _ = sleeper.Process.Wait() }()
	time.Sleep(300 * time.Millisecond)
	var w childWatch
	w.set(sleeper.Process.Pid)
	var sub *testing.T
	t.Run("stalled", func(st *testing.T) {
		sub = st
		failOrSkipStalled(st, &w, "the wait ran out")
	})
	if !sub.Skipped() {
		t.Error("a never-ran child did not skip")
	}
}

// execBounded: a tool that finishes returns its output; one that sits past
// the bound without running is killed and the test skips.
func TestExecBoundedReturnsOrGivesUpAtItsBound(t *testing.T) {
	pinStalled(t, "sleep")
	out, err := execBounded(t, time.Minute, true, "sh", "-c", "echo out; echo err >&2")
	if err != nil || !strings.Contains(string(out), "out") || !strings.Contains(string(out), "err") {
		t.Errorf("combined = %q, %v", out, err)
	}
	out, err = execBounded(t, time.Minute, false, "sh", "-c", "echo out; echo err >&2")
	if err != nil || strings.Contains(string(out), "err") {
		t.Errorf("stdout only = %q, %v", out, err)
	}
	pidFile := filepath.Join(t.TempDir(), "pid")
	var sub *testing.T
	start := time.Now()
	t.Run("stalled", func(st *testing.T) {
		sub = st
		_, _ = execBounded(st, time.Second, false, "sh", "-c", "echo $$ > '"+pidFile+"'; exec sleep 30")
	})
	if !sub.Skipped() {
		t.Error("a tool that never ran past its bound did not skip")
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("execBounded returned after %v; the bound did not hold", d)
	}
	if b, err := os.ReadFile(pidFile); err == nil {
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 0 && processAlive(pid) {
			t.Errorf("the timed-out tool %d was left running", pid)
		}
	}
}

// blockedCPUStep: CPU a blocked process may add between two 100 ms samples.
// A loading one adds about 1 ms per ms it runs (LT stall probe, 2026-11-22).
const blockedCPUStep = 0.0005

// cli-core review of 46341adf: low CPU alone is not "never ran". A real
// ffmpeg that loaded its libraries and then blocked on its input is a hang
// the gate must FAIL, not skip.
func TestABlockedFFmpegThatLoadedItsLibrariesIsNotAStall(t *testing.T) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	// No -loglevel quiet: its banner on stderr is the readiness signal.
	cmd := exec.Command(bin, "-nostats", "-f", "s16le", "-i", "pipe:0", "-f", "null", "-")
	stdin, err := cmd.StdinPipe() // held open: ffmpeg blocks reading it
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	// Ready = ffmpeg's own word that main runs (the "ffmpeg version" banner,
	// printed after dyld and the constructors), then CPU flat between two
	// 100 ms samples = blocked on its input. Mapped rows or flat CPU alone are
	// not enough: on macOS ffmpeg shows 5-20 txt rows with under 5 ms of CPU
	// while dyld is still loading, and a loaded host can deschedule it there,
	// which also reads as flat CPU (release F2 cli-ci 0.2.21; cli-core review).
	banner := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(stderr)
		seen := false
		for sc.Scan() { // drains stderr to EOF so ffmpeg never blocks writing it
			if !seen && strings.HasPrefix(sc.Text(), "ffmpeg version") {
				seen = true
				close(banner)
			}
		}
	}()
	deadline := time.Now().Add(slowHostWait)
	select {
	case <-banner:
	case <-time.After(time.Until(deadline)):
		t.Skip("ffmpeg never reached main (this host stalled it)")
	}
	for prev := -1.0; ; {
		cpu := readProc(cmd.Process.Pid).CPU
		if prev >= 0 && cpu-prev < blockedCPUStep {
			break
		}
		prev = cpu
		if time.Now().After(deadline) {
			t.Skip("ffmpeg never settled blocked on its input (this host stalled it)")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if never, _ := childNeverRan(cmd.Process.Pid); never {
		t.Error("an ffmpeg that loaded its libraries and blocked on input was called never-ran")
	}
}

// pinStalled makes the live processes whose executable is named exe read as
// having used no CPU, for the rest of the test. A real sleep that ran uses
// 2-4 ms (LT-TO5 measured), near the 5 ms threshold, so the stand-ins for a
// child stuck in its exec get their CPU pinned, as the mapping seam pinned
// their mapping before LT-TO5. Liveness, zombie and age stay real.
func pinStalled(t *testing.T, exe string) {
	t.Helper()
	old := readProc
	readProc = func(pid int) procInfo {
		in := old(pid)
		if in.Alive && !in.Zombie && filepath.Base(in.Exe) == exe {
			in.CPU = 0
		}
		return in
	}
	t.Cleanup(func() { readProc = old })
}
