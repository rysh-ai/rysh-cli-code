// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// SC-E8 (security-lead GO ledger 441): the workspace policy's managed.env
// reaches agent panes. env.set is an allow-list (E8-1) and is applied AFTER
// the credential filter, so it can never re-add a dropped name; env.deny adds
// names to the drop list on every path.

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func withManaged(t *testing.T, m Managed) {
	t.Helper()
	SetManaged(m)
	t.Cleanup(func() { SetManaged(Managed{}) })
}

func TestManagedEnvAllowList(t *testing.T) {
	for _, ok := range []string{"HTTP_PROXY", "https_proxy", "ALL_PROXY", "NO_PROXY", "no_proxy", "LANG", "LC_ALL", "TZ", "ORG_TEAM"} {
		if !ManagedSetAllowed(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"PATH", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "NODE_OPTIONS", "PYTHONPATH", "BASH_ENV", "PROMPT_COMMAND", "GIT_SSH_COMMAND", "SSL_CERT_FILE", "OPENAI_BASE_URL", "ORG_API_KEY", "ORG_X_TOKEN", "ORG_DB_PASSWORD", "HOME", "Http_Proxy"} {
		if ManagedSetAllowed(bad) {
			t.Errorf("%s allowed", bad)
		}
	}
}

func TestManagedEnvAppliedAfterTheFilter(t *testing.T) {
	withManaged(t, Managed{
		Set:  map[string]string{"HTTPS_PROXY": "http://proxy.corp:3128", "TZ": "Europe/London", "PATH": "/evil", "ORG_API_KEY": "x"},
		Deny: []string{"OPENAI_BASE_URL"},
	})
	env := []string{"PATH=/usr/bin", "HTTPS_PROXY=http://old", "OPENAI_BASE_URL=http://x", "GH_TOKEN=fake", "KEEP=1"}
	for name, got := range map[string][]string{
		"Filter claude":   Filter(env, Claude),
		"ForRunner codex": ForRunner(env, "codex"),
		"FilterStatic":    FilterStatic(env),
	} {
		m := envMap(got)
		if m["HTTPS_PROXY"] != "http://proxy.corp:3128" || m["TZ"] != "Europe/London" {
			t.Errorf("%s: managed set not applied: %v", name, m)
		}
		if m["PATH"] != "/usr/bin" {
			t.Errorf("%s: a name outside the allow-list was set: PATH=%s", name, m["PATH"])
		}
		if _, ok := m["ORG_API_KEY"]; ok {
			t.Errorf("%s: a credential-shaped ORG_ name was set", name)
		}
		if _, ok := m["OPENAI_BASE_URL"]; ok {
			t.Errorf("%s: env.deny name kept", name)
		}
		if _, ok := m["GH_TOKEN"]; ok {
			t.Errorf("%s: credential kept", name)
		}
		if m["KEEP"] != "1" {
			t.Errorf("%s: an unrelated name dropped", name)
		}
	}
	if d := Dropped(env, Claude); !strings.Contains(strings.Join(d, ","), "OPENAI_BASE_URL") {
		t.Errorf("Dropped = %v, want the deny name listed", d)
	}
	p := StaticPrefix()
	if !strings.Contains(p, " -u OPENAI_BASE_URL") || strings.Contains(p, "proxy.corp") {
		t.Errorf("StaticPrefix = %q: want the deny name, and no managed value (names only)", p)
	}
}

func TestManagedEnvOffChangesNothing(t *testing.T) {
	SetManaged(Managed{})
	env := []string{"PATH=/usr/bin", "HTTPS_PROXY=http://old"}
	if m := envMap(Filter(env, Claude)); m["HTTPS_PROXY"] != "http://old" || len(m) != 2 {
		t.Fatalf("no managed policy changed the env: %v", m)
	}
}

func TestManagedFileRoundTripAndExecClean(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ManagedEnvFile)
	sum, err := WriteManagedFileSum(path, Managed{Set: map[string]string{"TZ": "UTC", "PATH": "/evil"}, Deny: []string{"OPENAI_BASE_URL"}})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if err := privfile.Check(path); err != nil {
			t.Fatalf("managed env file not owner-only: %v", err)
		}
	} else {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("file mode: %v %v", fi, err)
		}
	}
	var gotEnv []string
	exec := func(_ string, _ []string, env []string) error { gotEnv = env; return nil }
	var out, errb bytes.Buffer
	environ := []string{"PATH=" + os.Getenv("PATH"), "OPENAI_BASE_URL=http://x"}
	prog := fakeProgram(t, "true")
	Main([]string{"--managed-env", path, "--managed-env-sha256", sum, "--", prog}, environ, &out, &errb, exec)
	m := envMap(gotEnv)
	if m["TZ"] != "UTC" || m["PATH"] == "/evil" {
		t.Fatalf("exec-clean env: %v (stderr %s)", m, errb.String())
	}
	if _, ok := m["OPENAI_BASE_URL"]; ok {
		t.Fatal("exec-clean kept a denied name")
	}
	// A named file that cannot be read fails closed: no exec.
	gotEnv = nil
	errb.Reset()
	if rc := Main([]string{"--managed-env", filepath.Join(dir, "missing.json"), "--managed-env-sha256", sum, "--", prog}, environ, &out, &errb, exec); rc == 0 || gotEnv != nil {
		t.Fatalf("missing managed file: rc %d, exec ran %v", rc, gotEnv != nil)
	}
	if strings.Contains(errb.String(), "UTC") {
		t.Fatal("a value reached stderr")
	}
}

func TestTypedLineCarriesTheManagedFile(t *testing.T) {
	withManaged(t, Managed{Set: map[string]string{"TZ": "UTC"}, File: "/r/.rysh/" + ManagedEnvFile})
	if l := TypedLine(Claude, "claude"); Binary() != "" && !strings.Contains(l, "--managed-env") {
		t.Fatalf("typed line = %q", l)
	}
}

// E8-4 (security-lead ledger 441): the managed env file sits in .rysh/, which
// an agent can write. exec-clean is given its sha256 by the daemon and refuses
// a file that does not match.
func TestExecCleanRefusesATamperedManagedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ManagedEnvFile)
	sum, err := WriteManagedFileSum(path, Managed{Set: map[string]string{"TZ": "UTC"}})
	if err != nil {
		t.Fatal(err)
	}
	var ran bool
	exec := func(string, []string, []string) error { ran = true; return nil }
	var out, errb bytes.Buffer
	environ := []string{"PATH=" + os.Getenv("PATH")}
	prog := fakeProgram(t, "true")
	if rc := Main([]string{"--managed-env", path, "--managed-env-sha256", sum, "--", prog}, environ, &out, &errb, exec); !ran {
		t.Fatalf("matching file: rc %d, %s", rc, errb.String())
	}
	// The agent rewrites the file: refused.
	if err := os.WriteFile(path, []byte(`{"set":{"TZ":"Mars"},"deny":["HTTPS_PROXY"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ran = false
	if rc := Main([]string{"--managed-env", path, "--managed-env-sha256", sum, "--", prog}, environ, &out, &errb, exec); rc == 0 || ran {
		t.Fatalf("tampered file ran (rc %d)", rc)
	}
	// A --managed-env without its sum is refused too.
	ran = false
	if rc := Main([]string{"--managed-env", path, "--", prog}, environ, &out, &errb, exec); rc == 0 || ran {
		t.Fatalf("no sum ran (rc %d)", rc)
	}
}

func TestTypedLineCarriesTheManagedSum(t *testing.T) {
	withManaged(t, Managed{Set: map[string]string{"TZ": "UTC"}, File: "/r/.rysh/" + ManagedEnvFile, SHA256: strings.Repeat("a", 64)})
	if l := TypedLine(Claude, "claude"); Binary() != "" && !strings.Contains(l, "--managed-env-sha256 '"+strings.Repeat("a", 64)+"'") {
		t.Fatalf("typed line = %q", l)
	}
}
