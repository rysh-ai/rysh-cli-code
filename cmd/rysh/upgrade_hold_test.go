// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// deadPID returns the pid of a process that has already exited.
func deadPID(t *testing.T) int {
	t.Helper()
	c := exec.Command("/usr/bin/true")
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	return c.Process.Pid
}

// liveProc starts a process that runs the script at path (or sleep when path is
// "") and stops it when the test ends. The script blocks in the shell itself
// (read on a pipe the test holds open), never exec: an exec would replace
// "/bin/sh <path>" with the next program, and ps would no longer name the
// script (the first stage run, 12-05, saw /bin/sleep and no slot-run).
func liveProc(t *testing.T, path string) int {
	t.Helper()
	var c *exec.Cmd
	if path == "" {
		c = exec.Command("/bin/sleep", "60")
	} else {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nread x\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		c = exec.Command("/bin/sh", path)
		in, err := c.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = in.Close() })
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
	return c.Process.Pid
}

// fakeSlotRun starts a live process whose command line runs a script named
// slot-run, as a real heavy run's slot-run does.
func fakeSlotRun(t *testing.T) int {
	return liveProc(t, filepath.Join(t.TempDir(), "slot-run"))
}

func writeHold(t *testing.T, dir string, lines ...string) {
	t.Helper()
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "upgrade-hold"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeHoldsReadsLiveLines(t *testing.T) {
	dir := t.TempDir()
	if got := upgradeHolds(dir); len(got) != 0 {
		t.Fatalf("missing file: want no hold, got %q", got)
	}
	sr := fakeSlotRun(t)
	writeHold(t, dir,
		fmt.Sprintf("cli-core %d dead-run", deadPID(t)),
		"garbage-line", "x notapid y",
		fmt.Sprintf("Cli-core %d upper-case-owner", sr),
		fmt.Sprintf("-cli %d dash-first-owner", sr),
		fmt.Sprintf("%s %d owner-over-41", "c"+strings.Repeat("x", 41), sr),
		fmt.Sprintf("cli-core %d", sr),
		fmt.Sprintf("cli-core +%d signed-pid", sr),
		fmt.Sprintf("cli-core %d label with spaces", sr),
		fmt.Sprintf("cli-core %d %s", sr, strings.Repeat("l", 61)),
	)
	if got := upgradeHolds(dir); len(got) != 0 {
		t.Fatalf("dead pid and malformed lines: want no hold, got %q", got)
	}
	want := fmt.Sprintf("t3w-reach %d t3w-reach-aff-10c:a.1", sr)
	writeHold(t, dir, fmt.Sprintf("cli-core %d dead-run", deadPID(t)), want)
	if got := upgradeHolds(dir); len(got) != 1 || got[0] != want {
		t.Fatalf("one live line of two: got %q", got)
	}
	want = fmt.Sprintf("c %d %s", sr, strings.Repeat("l", 60))
	writeHold(t, dir, want)
	if got := upgradeHolds(dir); len(got) != 1 || got[0] != want {
		t.Fatalf("one-letter owner, 60-byte label (slot-run's own limits): got %q", got)
	}
}

// security-lead 1689 UH-1: a line left behind whose pid is reused by a
// long-lived process must not hold upgrades for good, so only a live slot-run
// holds.
func TestUpgradeHoldIgnoresALiveNonSlotRunPID(t *testing.T) {
	dir := t.TempDir()
	writeHold(t, dir,
		fmt.Sprintf("cli-core %d reused-by-sleep", liveProc(t, "")),
		fmt.Sprintf("cli-core %d reused-by-another-script", liveProc(t, filepath.Join(t.TempDir(), "slot-run-not"))),
		fmt.Sprintf("cli-core %d reused-by-this-test", os.Getpid()),
	)
	if got := upgradeHolds(dir); len(got) != 0 {
		t.Fatalf("live pids that are not slot-run: want no hold, got %q", got)
	}
}

func TestMaybeUpgradeDaemonWaitsForHold(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{RyshDir: dir, UpgradeOnAttach: "auto"}
	old := session.Record{Name: "s", Version: "v0.0.0-old", BinHash: "000000000000"}
	if r, _ := maybeUpgradeDaemon(cfg, false, false, old); !r {
		t.Fatal("no hold file: auto mode must restart an older daemon")
	}
	writeHold(t, dir, fmt.Sprintf("oss-worker %d oss-fast-a4", fakeSlotRun(t)))
	if r, _ := maybeUpgradeDaemon(cfg, false, false, old); r {
		t.Fatal("live hold: auto mode must not restart")
	}
	if r, _ := maybeUpgradeDaemon(cfg, true, false, old); r {
		t.Fatal("live hold: --upgrade without --force must not restart")
	}
	if r, _ := maybeUpgradeDaemon(cfg, true, true, old); !r {
		t.Fatal("--upgrade --force skips the hold")
	}
	writeHold(t, dir, fmt.Sprintf("oss-worker %d oss-fast-a4", deadPID(t)))
	if r, _ := maybeUpgradeDaemon(cfg, false, false, old); !r {
		t.Fatal("only a dead pid in the hold file: auto mode must restart")
	}
}

// security-lead 15628/15629 LOW-1: a label with ESC or another control byte
// is not slot-run's shape, so it holds nothing and is never printed; the
// note a real line prints carries no control byte.
func TestUpgradeHeldPrintsNoControlBytes(t *testing.T) {
	dir := t.TempDir()
	sr := fakeSlotRun(t)
	var buf bytes.Buffer
	old := upgradeHoldOut
	upgradeHoldOut = &buf
	t.Cleanup(func() { upgradeHoldOut = old })
	for _, bad := range []string{"run\x1b]0;owned\x07", "a\x1b[2Jb", "run\rlabel", "run\x7f", "run\tx"} {
		writeHold(t, dir, fmt.Sprintf("cli-core %d %s", sr, bad))
		if upgradeHeld(dir, "s") {
			t.Fatalf("control label %q must hold nothing", bad)
		}
		if buf.Len() != 0 {
			t.Fatalf("control label %q: nothing may be printed, got %q", bad, buf.String())
		}
	}
	writeHold(t, dir, fmt.Sprintf("cli-core %d atlas-aff-a", sr))
	if !upgradeHeld(dir, "s") {
		t.Fatal("a live slot-run line must hold")
	}
	for _, c := range buf.Bytes() {
		if (c < 0x20 && c != '\n') || c == 0x7f {
			t.Fatalf("deferral note carries control byte %#x: %q", c, buf.String())
		}
	}
}
