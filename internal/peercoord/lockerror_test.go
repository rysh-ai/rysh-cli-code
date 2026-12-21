// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package peercoord

import (
	"errors"
	"strings"
	"syscall"
	"testing"
)

// WIN-DESK (G10 run 20261208T015257Z, 12-08): on Windows lockFile is a stub that
// says peer agents need a Unix PTY host, but Start reported every lockFile error
// as "peer listener already owns this session", which read like a second daemon
// on the same session. Only a held lock is that; any other error keeps its text.
func TestLockErrorNamesOnlyAHeldLockAsOwned(t *testing.T) {
	if err := lockError(syscall.EWOULDBLOCK); err == nil || !strings.Contains(err.Error(), "already owns this session") {
		t.Fatalf("held lock: got %v, want already owns this session", err)
	}
	stub := errors.New("managed peer agents require a Unix PTY host; use WSL on Windows")
	err := lockError(stub)
	if err == nil || strings.Contains(err.Error(), "already owns") || !strings.Contains(err.Error(), "Unix PTY host") {
		t.Fatalf("other lock error: got %v, want the stub text and not already owns", err)
	}
	if err := lockError(syscall.EBADF); err == nil || strings.Contains(err.Error(), "already owns") {
		t.Fatalf("EBADF: got %v, want an error that is not already owns", err)
	}
}
