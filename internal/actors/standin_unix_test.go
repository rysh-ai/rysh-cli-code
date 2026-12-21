// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package actors

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// placeStandIn puts this test binary at dst, as a stand-in that sleeps for its
// last argument (runStandIn). It is a clone (APFS) or a hard link (Linux)
// where the file system allows, else a copy: always the same bytes, so the
// same signature, never a new image.
func placeStandIn(t *testing.T, dst string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		t.Fatalf("resolve executable: %v", err)
	}
	if err := cloneFile(self, dst); err != nil {
		copyExecutable(t, self, dst)
	}
}

// A process without a -test.* argument is a stand-in whatever its other
// arguments: it never runs the tests, which would start more stand-ins (15388
// MED-1). Pure: standInFor only reads the args.
func TestStandInForNeverRunsTestsWithoutATestFlag(t *testing.T) {
	cases := []struct {
		args []string
		act  standInAction
		secs int
	}{
		{[]string{"actors.test", "-test.paniconexit0", "-test.timeout=10m0s"}, runTests, 0},
		{[]string{"actors.test", "-test.run=^TestStrictUpstreamHelperProcess$", "-test.count=1"}, runTests, 0},
		{[]string{"ryshdecoy", "60"}, standInSleep, 60},
		{[]string{"python3.12", "/x/aider", "60"}, standInSleep, 60},
		{[]string{"claude", "--version"}, standInRefuse, 0},
		{[]string{"claude", "60", "x"}, standInRefuse, 0},
		{[]string{"claude"}, standInRefuse, 0},
	}
	for _, c := range cases {
		act, secs := standInFor(c.args)
		if act != c.act || secs != c.secs {
			t.Errorf("standInFor(%q) = %d, %d; want %d, %d", c.args, act, secs, c.act, c.secs)
		}
	}
}

// A child killed before its test stops it is reported, not taken as an
// answer (GK-ACTORS). /bin/sleep is a platform binary, so this test starts no
// new image for Gatekeeper to scan.
func TestStandInGoneReportsAKilledChild(t *testing.T) {
	const exe = "/bin/sleep"
	cmd := exec.Command(exe, "60")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start %s: %v", exe, err)
	}
	pid := cmd.Process.Pid
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	want, err := filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatalf("resolve %s: %v", exe, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for processRealExe(pid) != want {
		if time.Now().After(deadline) {
			t.Fatalf("processRealExe(%d) = %q, want %q: the child did not start", pid, processRealExe(pid), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := standInGone(pid, exe); err != nil {
		t.Fatalf("standInGone on the running child = %v, want nil", err)
	}
	// Killed by someone other than its test's stop, as Gatekeeper does; not
	// reaped, as a test's child is not until its cleanup.
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("kill: %v", err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for standInGone(pid, exe) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("standInGone(%d) stayed nil after the child was killed: "+
				"a test would take a dead stand-in's answers as real", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Every stand-in is this test binary, byte for byte, so it is an image macOS
// has already let run, not a new one Gatekeeper scans (GK-ACTORS).
func TestStandInsAreThisTestBinary(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	placed := filepath.Join(keptFixtureDir(t), "ryshselfprobe")
	buildSleeper(t, placed)
	want, err := os.ReadFile(self)
	if err != nil {
		t.Fatalf("read %s: %v", self, err)
	}
	got, err := os.ReadFile(placed)
	if err != nil {
		t.Fatalf("read %s: %v", placed, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the stand-in (%d bytes) is not this test binary (%d bytes): "+
			"a new image is one more Gatekeeper scan", len(got), len(want))
	}
}
