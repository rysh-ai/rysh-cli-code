// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package agentenv

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// N3-CX part 1: exec-clean starts opencode's private server in the pane's own
// environment (as opencode --standalone does), hands the TUI its stdin lease,
// tells the daemon where it is through a one-use 0600 handoff file, and execs
// the TUI with --server. The password never appears in argv or the typed line.

func fakeOpenCodeBin(t *testing.T, line string) (bin, record string) {
	t.Helper()
	// Not t.TempDir: the fake writes "closed" when its lease ends, which can
	// race the strict TempDir cleanup.
	dir, err := os.MkdirTemp("", "fake-opencode")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	bin, record = filepath.Join(dir, "opencode"), filepath.Join(dir, "record")
	script := "#!/bin/sh\n" +
		"echo \"$@\" > " + record + "\n" +
		"echo \"pw=${OPENCODE_PASSWORD:+set}\" >> " + record + "\n" +
		"echo '" + line + "'\n" +
		"cat >/dev/null\n" +
		"echo closed >> " + record + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, record
}

func handoffDir(t *testing.T) string {
	d := filepath.Join(t.TempDir(), "opencode")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestExecCleanStartsAPrivateOpenCodeServer(t *testing.T) {
	bin, record := fakeOpenCodeBin(t, `{"url":"http://127.0.0.1:41234"}`)
	handoff := filepath.Join(handoffDir(t), "pane-1.json")
	var gotArgv, gotEnv []string
	fake := func(p string, argv, env []string) error { gotArgv, gotEnv = argv, env; return nil }
	env := append(fakeEnv("RYSH_PANE"), "OPENCODE_PASSWORD=inherited-other")
	var stderr bytes.Buffer
	rc := Main([]string{"--agent", "opencode", "--opencode-server", handoff, "--", bin, "--session", "ses_x", "--model", "a/b"}, env, &bytes.Buffer{}, &stderr, fake)
	t.Cleanup(closeOpenCodeLeases)
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
	}
	if strings.Join(gotArgv, " ") != bin+" --server http://127.0.0.1:41234 --session ses_x --model a/b" {
		t.Fatalf("argv = %v", gotArgv)
	}
	raw, err := os.ReadFile(handoff)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(handoff); fi.Mode().Perm() != 0o600 {
		t.Fatalf("handoff mode %v", fi.Mode().Perm())
	}
	var h struct{ URL, Password string }
	if json.Unmarshal(raw, &h) != nil || h.URL != "http://127.0.0.1:41234" || len(h.Password) < 32 {
		t.Fatalf("handoff = %+v", h)
	}
	n := 0
	for _, kv := range gotEnv {
		if strings.HasPrefix(kv, "OPENCODE_PASSWORD=") {
			n++
			if kv != "OPENCODE_PASSWORD="+h.Password {
				t.Fatal("the TUI does not get its server's password")
			}
		}
	}
	if n != 1 {
		t.Fatalf("OPENCODE_PASSWORD set %d times", n)
	}
	if strings.Contains(strings.Join(gotArgv, " "), h.Password) || strings.Contains(stderr.String(), h.Password) {
		t.Fatal("the password is in argv or stderr")
	}
	rec, _ := os.ReadFile(record)
	if !strings.HasPrefix(string(rec), "serve --stdio --hostname 127.0.0.1 --port 0\npw=set\n") || strings.Contains(string(rec), h.Password) {
		t.Fatalf("server record = %q", rec)
	}
	// The TUI holds the lease: when it is gone, the server's stdin closes.
	closeOpenCodeLeases()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(record); strings.Contains(string(b), "closed") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("closing the lease did not end the server")
}

// No usable private server: opencode still starts, as before, with no
// --server and no handoff, and the pane is told mid-turn delivery is off.
func TestExecCleanOpenCodeServerFallsBack(t *testing.T) {
	for name, line := range map[string]string{"non-loopback": `{"url":"http://10.0.0.5:4096"}`, "no url line": "server listening"} {
		bin, _ := fakeOpenCodeBin(t, line)
		handoff := filepath.Join(handoffDir(t), "pane-1.json")
		var gotArgv []string
		fake := func(p string, argv, env []string) error { gotArgv = argv; return nil }
		var stderr bytes.Buffer
		rc := Main([]string{"--agent", "opencode", "--opencode-server", handoff, "--", bin, "--session", "ses_x"}, fakeEnv("RYSH_PANE"), &bytes.Buffer{}, &stderr, fake)
		closeOpenCodeLeases()
		if rc != 0 || strings.Join(gotArgv, " ") != bin+" --session ses_x" {
			t.Errorf("%s: rc=%d argv=%v", name, rc, gotArgv)
		}
		if _, err := os.Stat(handoff); !os.IsNotExist(err) {
			t.Errorf("%s: a handoff was written", name)
		}
		if !strings.Contains(stderr.String(), "mid-turn delivery is off") {
			t.Errorf("%s: stderr = %q", name, stderr.String())
		}
	}
}

func TestTypedLineCarriesTheOpenCodeServerFlag(t *testing.T) {
	old := Binary()
	SetBinaryForTest("/opt/rysh/bin/rysh")
	t.Cleanup(func() { SetBinaryForTest(old) })
	line := TypedLineUnlessWith(OpenCode, "", "opencode --session 'ses_x'", "--opencode-server", "/r/opencode/p.json")
	if !strings.Contains(line, "exec-clean --agent opencode --opencode-server '/r/opencode/p.json' -- opencode --session") {
		t.Fatalf("line = %q", line)
	}
}

// OC-2 (security-lead ledger 553): the lease must pass to the TUI before the
// daemon is told where the server is. A failing hand-over (always on
// Windows) must leave no handoff, not even briefly, or the daemon could adopt
// a server that is ending and later steer to a port another process took.
func TestExecCleanNoHandoffWhenTheLeaseCannotPass(t *testing.T) {
	bin, _ := fakeOpenCodeBin(t, `{"url":"http://127.0.0.1:41234"}`)
	handoff := filepath.Join(handoffDir(t), "pane-1.json")
	old := keepAcrossExecFn
	t.Cleanup(func() { keepAcrossExecFn = old })
	sawHandoff := false
	keepAcrossExecFn = func(*os.File) error {
		_, err := os.Stat(handoff)
		sawHandoff = err == nil
		return errors.New("no lease")
	}
	var gotArgv []string
	fake := func(p string, argv, env []string) error { gotArgv = argv; return nil }
	var stderr bytes.Buffer
	rc := Main([]string{"--agent", "opencode", "--opencode-server", handoff, "--", bin, "--session", "ses_x"}, fakeEnv("RYSH_PANE"), &bytes.Buffer{}, &stderr, fake)
	closeOpenCodeLeases()
	if sawHandoff {
		t.Error("the handoff existed before the lease passed")
	}
	if _, err := os.Stat(handoff); !os.IsNotExist(err) {
		t.Error("a handoff is left after the lease failed")
	}
	if rc != 0 || strings.Join(gotArgv, " ") != bin+" --session ses_x" || !strings.Contains(stderr.String(), "mid-turn delivery is off") {
		t.Errorf("rc=%d argv=%v stderr=%q", rc, gotArgv, stderr.String())
	}
}
