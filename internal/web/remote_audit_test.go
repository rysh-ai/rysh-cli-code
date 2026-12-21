// SPDX-License-Identifier: Apache-2.0

package web

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// Design 119 S1 audit (R-7): one JSON line per event, owner-only, rotating at
// a size with 5 files kept, and a failed write is counted, never dropped.

func auditLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("not a JSON line: %q", sc.Text())
		}
		out = append(out, m)
	}
	return out
}

func TestRemoteAuditWritesOwnerOnlyJSONLines(t *testing.T) {
	dir := t.TempDir()
	a := newRemoteAudit(dir)
	a.Write(AuditEntry{Device: "d-1", Route: "shared", Source: "10.0.0.5:1", Action: "connect", Result: "ok"})
	path := filepath.Join(dir, "audit", "remote.jsonl")
	lines := auditLines(t, path)
	if len(lines) != 1 || lines[0]["device"] != "d-1" || lines[0]["action"] != "connect" || lines[0]["time"] == "" {
		t.Fatalf("lines = %v", lines)
	}
	if !ownerOnly(t, path) {
		t.Fatalf("audit %s is not owner-only (want 0600)", path)
	}
}

func TestRemoteAuditRotatesKeepingFive(t *testing.T) {
	dir := t.TempDir()
	a := newRemoteAudit(dir)
	a.maxBytes = 400
	for i := 0; i < 60; i++ {
		a.Write(AuditEntry{Device: fmt.Sprintf("d-%03d", i), Route: "shared", Action: "connect", Result: "ok"})
	}
	base := filepath.Join(dir, "audit", "remote.jsonl")
	for _, n := range []string{"", ".1", ".2", ".3", ".4", ".5"} {
		fi, err := os.Stat(base + n)
		if err != nil {
			t.Fatalf("%s missing: %v", base+n, err)
		}
		if !ownerOnly(t, base+n) || fi.Size() > 400 {
			t.Fatalf("%s mode %v size %d", base+n, fi.Mode().Perm(), fi.Size())
		}
	}
	if _, err := os.Stat(base + ".6"); err == nil {
		t.Fatal("a 6th rotated file was kept")
	}
	if first := auditLines(t, base)[0]; first["action"] != "rotate" {
		t.Fatalf("a fresh file starts with %v, want the rotate line", first)
	}
	if n, _ := a.Health(); n != 0 {
		t.Fatalf("%d failures on a good dir", n)
	}
}

func TestRemoteAuditFailureIsVisible(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "audit"), []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newRemoteAudit(dir)
	a.Write(AuditEntry{Device: "d-1", Action: "connect", Result: "ok"})
	if n, last := a.Health(); n != 1 || last == "" || strings.Contains(last, "d-1") {
		t.Fatalf("Health = %d %q, want 1 failure with an error that names no device", n, last)
	}
}

// One writer per rysh dir in this process (security-lead-rysh-code 15189
// LOW-1): the relay route and the web reach/DeviceAdmin paths share it, so
// two writers can never rotate remote.jsonl under each other.
func TestRemoteAuditIsOneWriterPerDir(t *testing.T) {
	dir := t.TempDir()
	if a, b := newRemoteAudit(dir), newRemoteAudit(dir); a != b {
		t.Fatal("two remote audit writers for one rysh dir")
	}
	if newRemoteAudit(dir) == newRemoteAudit(t.TempDir()) {
		t.Fatal("two rysh dirs share one writer")
	}
}

// ownerOnly reports whether path is readable by its owner alone: mode 0600 on
// unix, and on Windows (no mode bits) privfile's DACL check (15262 LOW-1).
func ownerOnly(t *testing.T, path string) bool {
	t.Helper()
	if runtime.GOOS == "windows" {
		if err := privfile.Check(path); err != nil {
			t.Logf("%s: %v", path, err)
			return false
		}
		return true
	}
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().Perm() == 0o600
}
