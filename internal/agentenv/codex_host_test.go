// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package agentenv

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// N3-CX Codex (out/n3/N3-CX-codex-steer-design.md): `rysh codex-host
// --handoff <dir>/<pane>.json -- codex …` starts codex's app-server on a unix
// socket in the daemon's private dir, under a supervisor that holds the read
// end of a lease; it passes the write end across the exec to the TUI, which
// runs with --remote unix://<socket>. When the TUI ends, the lease ends and the
// supervisor stops the app-server. The env is the caller's, unchanged: codex
// keeps the typed line's static scrub (ORDER-64). Any failure runs plain codex.

func fakeCodexBin(t *testing.T, bind bool) (bin, record string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "fcx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	bin, record = filepath.Join(dir, "codex"), filepath.Join(dir, "record")
	serve := "exit 1\n"
	if bind {
		// The handler comes before the socket: the host may stop the server as
		// soon as the socket is there.
		serve = `exec python3 -I -c '
import os, signal, socket, sys
def stop(*a):
    open(sys.argv[2], "a").write("stopped\n"); os._exit(0)
signal.signal(signal.SIGTERM, stop)
s = socket.socket(socket.AF_UNIX); s.bind(sys.argv[1][len("unix://"):]); s.listen(1)
while True: signal.pause()
' "$3" ` + record + "\n"
	}
	script := "#!/bin/sh\necho \"$@\" >> " + record + "\nif [ \"$1\" = app-server ]; then " + serve + "fi\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, record
}

// codexHostDir is a short private dir (a unix socket path is capped near 104 bytes).
func codexHostDir(t *testing.T, mode os.FileMode) string {
	t.Helper()
	base, err := os.MkdirTemp("", "cxh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	d := filepath.Join(base, "codex")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, mode); err != nil {
		t.Fatal(err)
	}
	return d
}

// inProcessSupervisor runs the supervisor in this test process.
func inProcessSupervisor(t *testing.T) {
	t.Helper()
	old := startCodexSupervisorFn
	startCodexSupervisorFn = func(codex, sock string, lease *os.File, env []string) error {
		go func() { _ = codexServe(codex, sock, lease, env) }()
		return nil
	}
	t.Cleanup(func() { startCodexSupervisorFn = old; closeCodexLeases() })
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestCodexHostStartsAnAppServerAndExecsTheRemoteTUI(t *testing.T) {
	inProcessSupervisor(t)
	bin, record := fakeCodexBin(t, true)
	dir := codexHostDir(t, 0o700)
	handoff := filepath.Join(dir, "p1.json")
	sock := filepath.Join(dir, "p1.sock")
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=/h", "KEEP_ME=1"}
	var gotArgv, gotEnv []string
	fake := func(p string, argv, e []string) error { gotArgv, gotEnv = argv, e; return nil }
	var stderr bytes.Buffer
	if rc := CodexHostMain([]string{"--handoff", handoff, "--", bin, "-m", "o3"}, env, &stderr, fake); rc != 0 {
		t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
	}
	if want := bin + " --remote unix://" + sock + " -m o3"; strings.Join(gotArgv, " ") != want {
		t.Fatalf("argv = %v, want %s", gotArgv, want)
	}
	if strings.Join(gotEnv, "\n") != strings.Join(env, "\n") {
		t.Fatalf("env changed: %v", gotEnv)
	}
	fi, err := os.Stat(handoff)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("handoff %v %v", fi, err)
	}
	raw, _ := os.ReadFile(handoff)
	var h struct{ Socket string }
	if json.Unmarshal(raw, &h) != nil || h.Socket != sock {
		t.Fatalf("handoff = %s", raw)
	}
	rec, _ := os.ReadFile(record)
	if !strings.Contains(string(rec), "app-server --listen unix://"+sock) || strings.Contains(string(rec), "ws://") {
		t.Fatalf("app-server argv: %s", rec)
	}
	// The TUI ends: its lease closes, and the supervisor stops the app-server.
	closeCodexLeases()
	waitFor(t, "the app-server to be stopped", func() bool {
		b, _ := os.ReadFile(record)
		return strings.Contains(string(b), "stopped")
	})
	waitFor(t, "the socket to be removed", func() bool { _, err := os.Lstat(sock); return os.IsNotExist(err) })
}

func TestCodexHostRunsPlainCodexWhenItCannot(t *testing.T) {
	old := codexSocketWait
	codexSocketWait = 500 * time.Millisecond
	t.Cleanup(func() { codexSocketWait = old })
	for name, c := range map[string]struct {
		bind    bool
		mode    os.FileMode
		handoff func(dir string) string
	}{
		"dir not private": {true, 0o755, func(d string) string { return filepath.Join(d, "p1.json") }},
		"no socket":       {false, 0o700, func(d string) string { return filepath.Join(d, "p1.json") }},
		"not a .json":     {true, 0o700, func(d string) string { return filepath.Join(d, "p1") }},
		"path too long":   {true, 0o700, func(d string) string { return filepath.Join(d, strings.Repeat("p", 120)+".json") }},
	} {
		t.Run(name, func(t *testing.T) {
			inProcessSupervisor(t)
			bin, _ := fakeCodexBin(t, c.bind)
			dir := codexHostDir(t, c.mode)
			h := c.handoff(dir)
			var gotArgv []string
			fake := func(p string, argv, e []string) error { gotArgv = argv; return nil }
			var stderr bytes.Buffer
			if rc := CodexHostMain([]string{"--handoff", h, "--", bin, "-m", "o3"}, []string{"PATH=" + os.Getenv("PATH")}, &stderr, fake); rc != 0 {
				t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
			}
			if strings.Join(gotArgv, " ") != bin+" -m o3" {
				t.Fatalf("argv = %v (want plain codex)", gotArgv)
			}
			if !strings.Contains(stderr.String(), "mid-turn delivery is off") {
				t.Fatalf("stderr = %q", stderr.String())
			}
			if _, err := os.Lstat(h); err == nil {
				t.Fatal("a handoff was written for a server that is not there")
			}
		})
	}
}

func TestCodexHostUsage(t *testing.T) {
	var stderr bytes.Buffer
	if rc := CodexHostMain([]string{"--handoff", "/x/p1.json"}, nil, &stderr, func(string, []string, []string) error { return nil }); rc != 2 {
		t.Fatalf("rc=%d", rc)
	}
}
