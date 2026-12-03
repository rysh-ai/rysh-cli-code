// SPDX-License-Identifier: Apache-2.0

package web

// The remote-reach audit file (design 119 S1, R-7): one JSON line per
// connect, disconnect, login, approval, revoke, scope denial and rotation, in
// <ryshDir>/audit/remote.jsonl. Lines carry the device id, never a token or a
// code. The file rotates at 10 MB keeping 5 old files (remote.jsonl.1 newest
// .. .5 oldest), all owner-only, and the rotation is itself a line. A write
// that fails is counted and its error kept for `##rysh web devices`
// (Health), so a full disk or a broken dir is visible, never silent.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

const (
	auditMaxBytes = 10 << 20
	auditKeep     = 5
)

// AuditEntry is one audit line; Time is set by Write from the clock.
type AuditEntry struct {
	Time   string `json:"time"`
	Device string `json:"device,omitempty"`
	Route  string `json:"route,omitempty"`
	Source string `json:"source,omitempty"`
	Action string `json:"action"`
	Result string `json:"result"`
	Detail string `json:"detail,omitempty"`
}

type remoteAudit struct {
	path     string // "" writes nothing (no rysh dir)
	maxBytes int64
	now      func() time.Time

	mu       sync.Mutex
	failures int
	lastErr  string
}

// newRemoteAudit returns this process's one writer for ryshDir, so every
// path that audits there (web reach, DeviceAdmin, the relay route) rotates
// through the same lock (15189 LOW-1).
func newRemoteAudit(ryshDir string) *remoteAudit {
	if ryshDir == "" {
		return &remoteAudit{maxBytes: auditMaxBytes, now: time.Now}
	}
	if a, ok := sharedAudits.Load(ryshDir); ok {
		return a.(*remoteAudit)
	}
	a := &remoteAudit{maxBytes: auditMaxBytes, now: time.Now, path: filepath.Join(ryshDir, "audit", "remote.jsonl")}
	got, _ := sharedAudits.LoadOrStore(ryshDir, a)
	return got.(*remoteAudit)
}

// Write appends e. A nil audit or one with no path writes nothing.
func (a *remoteAudit) Write(e AuditEntry) {
	if a == nil || a.path == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	e.Time = a.now().UTC().Format(time.RFC3339Nano)
	line, err := json.Marshal(e)
	if err != nil {
		a.failLocked(err)
		return
	}
	line = append(line, '\n')
	if err := a.appendLocked(line); err != nil {
		a.failLocked(err)
	}
}

// sharedAudits holds the one writer per rysh dir (newRemoteAudit).
var sharedAudits sync.Map // ryshDir -> *remoteAudit

// AppendRemoteAudit appends e to <ryshDir>/audit/remote.jsonl for callers
// outside this package (the relay route, design 119 S3); "" writes nothing.
func AppendRemoteAudit(ryshDir string, e AuditEntry) {
	if ryshDir == "" {
		return
	}
	newRemoteAudit(ryshDir).Write(e)
}

// Health reports how many writes failed and the last error.
func (a *remoteAudit) Health() (int, string) {
	if a == nil {
		return 0, ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.failures, a.lastErr
}

func (a *remoteAudit) failLocked(err error) {
	a.failures++
	a.lastErr = err.Error()
}

func (a *remoteAudit) appendLocked(line []byte) error {
	if err := privfile.MkdirAllOwnerOnly(filepath.Dir(a.path)); err != nil {
		return fmt.Errorf("remote audit: %w", err)
	}
	fi, err := os.Stat(a.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return fmt.Errorf("remote audit: %w", err)
	case fi.Size()+int64(len(line)) > a.maxBytes:
		if err := a.rotateLocked(); err != nil {
			return err
		}
		rot, _ := json.Marshal(AuditEntry{Time: a.now().UTC().Format(time.RFC3339Nano), Action: "rotate", Result: "ok",
			Detail: fmt.Sprintf("kept %d files", auditKeep)})
		if err := a.writeLocked(append(rot, '\n')); err != nil {
			return err
		}
	}
	return a.writeLocked(line)
}

// writeLocked appends to the file, creating it owner-only first (privfile,
// so Windows gets its owner-only DACL too).
func (a *remoteAudit) writeLocked(line []byte) error {
	if _, err := os.Stat(a.path); errors.Is(err, os.ErrNotExist) {
		if err := privfile.WriteFile(a.path, nil); err != nil {
			return fmt.Errorf("remote audit: %w", err)
		}
	}
	f, err := os.OpenFile(a.path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return fmt.Errorf("remote audit: %w", err)
	}
	if _, err := f.Write(line); err != nil {
		f.Close()
		return fmt.Errorf("remote audit: %w", err)
	}
	return f.Close()
}

func (a *remoteAudit) rotateLocked() error {
	_ = os.Remove(fmt.Sprintf("%s.%d", a.path, auditKeep))
	for i := auditKeep - 1; i >= 1; i-- {
		from := fmt.Sprintf("%s.%d", a.path, i)
		if _, err := os.Stat(from); err == nil {
			if err := os.Rename(from, fmt.Sprintf("%s.%d", a.path, i+1)); err != nil {
				return fmt.Errorf("remote audit rotate: %w", err)
			}
		}
	}
	if err := os.Rename(a.path, a.path+".1"); err != nil {
		return fmt.Errorf("remote audit rotate: %w", err)
	}
	return nil
}
