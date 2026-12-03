// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// LT-TO4 (cli-core): at a bound, the log says what the test waited on: every
// goroutine's stack and the test process's tree (state, CPU, age, executable,
// mapped files per pid), so the next stall that the gate does not catch shows
// where it is.
func TestDumpWaitStateNamesTheTreeAndTheGoroutines(t *testing.T) {
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill(); _, _ = child.Process.Wait() }()
	time.Sleep(200 * time.Millisecond)
	var buf bytes.Buffer
	dumpWaitState(&buf)
	out := buf.String()
	for _, want := range []string{"goroutines", "goroutine ", "process tree", "pid " + strconv.Itoa(child.Process.Pid), "sleep"} {
		if !strings.Contains(out, want) {
			t.Errorf("the dump lacks %q:\n%.600s", want, out)
		}
	}
}

// LT-TO4 (cli-core): encode() bounds ffmpeg in production too: a stuck ffmpeg
// is killed with its whole process group and the error says it timed out.
func TestEncodeGivesUpOnAStuckFFmpeg(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	fakeFFmpeg(t, "/bin/sleep 30 & echo $! > '"+pidFile+"'; wait")
	old := ffmpegTimeout
	ffmpegTimeout = 5 * time.Second
	t.Cleanup(func() { ffmpegTimeout = old })
	r := newEncodeTestRecorder(t)
	start := time.Now()
	err := r.encode()
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("encode = %v, want a timed-out error", err)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("encode returned after %v; the bound did not hold", d)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		skipIfKilledUnstarted(t, encodeWatch(r))
		t.Fatalf("the fake ffmpeg's child never started: %v", err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && processAlive(pid) {
		time.Sleep(50 * time.Millisecond)
	}
	if processAlive(pid) {
		t.Fatalf("ffmpeg's child %d outlived the timeout: the group was not killed", pid)
	}
	assertNoPart(t, r)
}
