// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cdp

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// LT-TO5: OnTimeout gets the browser's pid while it is still alive, before
// the launcher kills it, so a test can take its evidence then.
func TestLaunchTimeoutCallsOnTimeoutBeforeTheKill(t *testing.T) {
	stub := filepath.Join(t.TempDir(), "never-listens")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var started, atKill int
	var aliveAtKill bool
	b, err := Launch(context.Background(), LaunchOptions{BinPath: stub, UserDataDir: t.TempDir(), WaitTimeout: time.Second,
		OnStart: func(pid int) { started = pid },
		OnTimeout: func(pid int) {
			atKill = pid
			aliveAtKill = syscall.Kill(pid, 0) == nil
		}})
	if err == nil {
		b.Close()
		t.Fatal("a stub that never prints DevTools launched")
	}
	if atKill == 0 || atKill != started {
		t.Fatalf("OnTimeout saw pid %d, the browser was %d", atKill, started)
	}
	if !aliveAtKill {
		t.Error("OnTimeout ran after the browser was already killed")
	}
	if syscall.Kill(started, 0) == nil {
		t.Errorf("the timed-out browser %d was left running", started)
	}
}

// A browser that exits by itself is no timeout: OnTimeout stays silent.
func TestLaunchEarlyExitDoesNotCallOnTimeout(t *testing.T) {
	stub := filepath.Join(t.TempDir(), "dies-at-once")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	called := false
	b, err := Launch(context.Background(), LaunchOptions{BinPath: stub, UserDataDir: t.TempDir(), WaitTimeout: 30 * time.Second,
		OnTimeout: func(int) { called = true }})
	if err == nil {
		b.Close()
		t.Fatal("launch of a dead browser succeeded")
	}
	if called {
		t.Error("OnTimeout was called for a browser that exited by itself")
	}
}
