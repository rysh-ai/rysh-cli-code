// SPDX-License-Identifier: Apache-2.0

package cdp

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// removeAllSettled removes dir, retrying while something still writes into
// it (or makes it again), for at most timeout: it returns nil once dir is gone
// and stays gone for a moment, else an error.
func removeAllSettled(dir string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		err := os.RemoveAll(dir)
		if err == nil {
			time.Sleep(100 * time.Millisecond)
			if _, serr := os.Stat(dir); os.IsNotExist(serr) {
				return nil
			}
			err = fmt.Errorf("%s came back after it was removed", dir)
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// settledTempDir is t.TempDir for tests that start a real Chromium: its
// cleanup outlasts the browser's helper processes, which keep writing the
// profile for a moment after the main process is gone.
func settledTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cdp-"+strings.ReplaceAll(t.Name(), "/", "_")+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := removeAllSettled(dir, 15*time.Second); err != nil {
			t.Errorf("TempDir cleanup: %v", err)
		}
	})
	return dir
}

// A Chromium whose main process was killed leaves helper processes that keep
// writing the profile for a moment; t.TempDir's one RemoveAll then fails with
// "directory not empty" under load (release v0.2.19 freeze cli-ci). These pin
// the retrying cleanup the real-browser tests use instead.
func TestRemoveAllSettledOutlastsALateWriter(t *testing.T) {
	root, err := os.MkdirTemp("", "cdp-settled-")
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(root, "e2e", "headless", "Default")
	if err := os.MkdirAll(profile, 0o755); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; !stop.Load(); i++ {
			_ = os.MkdirAll(profile, 0o755)
			_ = os.WriteFile(filepath.Join(profile, "f"+strconv.Itoa(i)), []byte("x"), 0o644)
			time.Sleep(time.Millisecond)
		}
	}()
	time.AfterFunc(300*time.Millisecond, func() { stop.Store(true) })
	if err := removeAllSettled(root, 5*time.Second); err != nil {
		t.Fatalf("removeAllSettled with a writer that stops: %v", err)
	}
	<-done
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("root still there: %v", err)
	}
}

func TestRemoveAllSettledGivesUpOnAWriterThatNeverStops(t *testing.T) {
	root := t.TempDir()
	profile := filepath.Join(root, "p")
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; !stop.Load(); i++ {
			_ = os.MkdirAll(profile, 0o755)
			_ = os.WriteFile(filepath.Join(profile, "f"+strconv.Itoa(i)), []byte("x"), 0o644)
		}
	}()
	start := time.Now()
	_ = removeAllSettled(root, 200*time.Millisecond)
	elapsed := time.Since(start)
	stop.Store(true)
	<-done
	if elapsed > 2*time.Second {
		t.Fatalf("removeAllSettled must give up near its timeout, took %s", elapsed)
	}
}
