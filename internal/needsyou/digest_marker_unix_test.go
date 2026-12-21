// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package needsyou

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// MORNING-REPORT step 2 r2 (security-lead-rysh-code row 15854 LOW-1): the
// notifier reads the daily marker from a dir a pane can write: a link, a FIFO
// or a long file is no marker, and a FIFO never hangs the notifier.
func TestDigestMarkerRefusesLinksFIFOsAndLongFiles(t *testing.T) {
	const date = "2026-12-06"
	dir := t.TempDir()

	real := filepath.Join(t.TempDir(), "elsewhere")
	os.WriteFile(real, []byte(date+"\n"), 0o600)
	linked := filepath.Join(dir, "linked")
	os.Symlink(real, linked)
	if got := digestDate(linked); got != "" {
		t.Errorf("marker through a link = %q", got)
	}

	long := filepath.Join(dir, "long")
	os.WriteFile(long, []byte(date+strings.Repeat(" ", 60)+"\n"), 0o600)
	if got := digestDate(long); got != "" {
		t.Errorf("a 71-byte marker = %q", got)
	}
	plain := filepath.Join(dir, "plain")
	os.WriteFile(plain, []byte(date+"\n"), 0o600)
	if got := digestDate(plain); got != date {
		t.Errorf("a plain marker = %q", got)
	}

	for _, held := range []bool{false, true} {
		p := filepath.Join(dir, "fifo-"+map[bool]string{false: "free", true: "held"}[held])
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
		if held { // a writer with text in it: a reader that does not check the type blocks on the read
			w, err := os.OpenFile(p, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			w.WriteString(date + "\n")
			t.Cleanup(func() { w.Close() })
		} else { // no writer: an open without O_NONBLOCK blocks; cleanup frees it
			t.Cleanup(func() {
				if w, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					w.Close()
				}
			})
		}
		done := make(chan string, 1)
		go func() { done <- digestDate(p) }()
		select {
		case got := <-done:
			if got != "" {
				t.Errorf("marker from a FIFO (held %v) = %q", held, got)
			}
		case <-time.After(3 * time.Second):
			t.Errorf("the marker read hung on a FIFO (held %v)", held)
		}
	}
}
