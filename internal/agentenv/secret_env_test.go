// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// E1-CX (design out/founder-tools-e1cx-secret-env-design.md, security-lead
// ledger 487, EC-1/EC-2): `--secret-env NAME --secret-dir DIR` hands one
// allow-listed key to the agent through a one-shot 0600 file the daemon wrote
// in $HOME/.rysh/agent-secrets/<own pane id>; exec-clean reads it, removes it,
// and sets NAME. Names only in every output.

// fakeSecret is a fixture, not credential-shaped.
const fakeSecret = "fixture-secret-b"

const testPane = "0f0f0f0f-1111-2222-3333-444444444444"

// secretHome makes $HOME/.rysh/agent-secrets/<pane> (0700) holding name (mode).
func secretHome(t *testing.T, pane, name string, mode os.FileMode) (home, dir string) {
	t.Helper()
	home = t.TempDir()
	dir = filepath.Join(home, ".rysh", "agent-secrets", pane)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(fakeSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return home, dir
}

func runSecret(t *testing.T, kind, home, pane string, extra ...string) (rc int, env []string, stderr string, ran bool) {
	t.Helper()
	fake := func(_ string, _, e []string) error { env, ran = e, true; return nil }
	in := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "CURSOR_API_KEY=FAKE-OLD", "RYSH_PANE=" + pane}
	var errb bytes.Buffer
	args := append([]string{"--agent", kind}, extra...)
	args = append(args, "--", "/bin/echo", "hi")
	rc = Main(args, in, &bytes.Buffer{}, &errb, fake)
	return rc, env, errb.String(), ran
}

func TestSecretEnvHandsCursorItsKeyOnce(t *testing.T) {
	home, dir := secretHome(t, testPane, "CURSOR_API_KEY", 0o600)
	rc, env, stderr, ran := runSecret(t, "cursor", home, testPane, "--explain", "--secret-env", "CURSOR_API_KEY", "--secret-dir", dir)
	if runtime.GOOS == "windows" {
		// SecretEnvSupported refuses --secret-env on Windows (fail closed):
		// check that refusal; the hand-over itself cannot run there.
		if rc == 0 || ran || !strings.Contains(stderr, "not supported on Windows") || strings.Contains(stderr, fakeSecret) {
			t.Fatalf("windows: rc=%d ran=%v stderr=%q, want the --secret-env refusal", rc, ran, stderr)
		}
		t.Skip("SKIP on windows (NOT a pass): --secret-env is refused there (checked above); the one-shot hand-over is not checked")
	}
	if rc != 0 || !ran {
		t.Fatalf("rc=%d ran=%v stderr=%q", rc, ran, stderr)
	}
	if v, n := countName(env, "CURSOR_API_KEY"); n != 1 || v != fakeSecret {
		t.Fatalf("CURSOR_API_KEY set %d times (inherited value kept: %v)", n, v == "FAKE-OLD")
	}
	if _, err := os.Lstat(filepath.Join(dir, "CURSOR_API_KEY")); !os.IsNotExist(err) {
		t.Errorf("the one-shot file was not removed before the exec: %v", err)
	}
	if strings.Contains(stderr, fakeSecret) {
		t.Error("the value reached stderr")
	}
	if !strings.Contains(stderr, "secret-env CURSOR_API_KEY") {
		t.Errorf("--explain does not name the handed key: %q", stderr)
	}
}

func TestSecretEnvRefusals(t *testing.T) {
	type tc struct {
		why   string
		kind  string
		name  string
		mode  os.FileMode
		pane  string // RYSH_PANE in the env
		dirOf string // the pane id whose dir is passed ("" = the env pane)
		extra []string
	}
	cases := []tc{
		{why: "a name outside the kind's keep set", kind: "cursor", name: "OPENAI_API_KEY"},
		{why: "claude takes its account file, not this", kind: "claude", name: "ANTHROPIC_API_KEY"},
		{why: "codex waits for the proxy-profile check (EC-2)", kind: "codex", name: "OPENAI_API_KEY"},
		{why: "opencode waits for the proxy-profile check (EC-2)", kind: "opencode", name: "ANTHROPIC_API_KEY"},
		{why: "a file others can read", kind: "cursor", name: "CURSOR_API_KEY", mode: 0o640},
		{why: "another pane's dir (EC-1)", kind: "cursor", name: "CURSOR_API_KEY", dirOf: "aaaaaaaa-1111-2222-3333-444444444444"},
		{why: "a pane id that is a path", kind: "cursor", name: "CURSOR_API_KEY", pane: "../x"},
		{why: "no pane id", kind: "cursor", name: "CURSOR_API_KEY", pane: "-"},
		{why: "with --sandbox", kind: "cursor", name: "CURSOR_API_KEY", extra: []string{"--sandbox", "p", "--rysh-dir", "/r", "--workspace", "/w"}},
	}
	for _, c := range cases {
		t.Run(c.why, func(t *testing.T) {
			mode := c.mode
			if mode == 0 {
				mode = 0o600
			}
			dirPane := c.dirOf
			if dirPane == "" {
				dirPane = testPane
			}
			home, dir := secretHome(t, dirPane, c.name, mode)
			pane := c.pane
			switch pane {
			case "":
				pane = testPane
			case "-":
				pane = ""
			}
			extra := append([]string{"--secret-env", c.name, "--secret-dir", dir}, c.extra...)
			rc, _, stderr, ran := runSecret(t, c.kind, home, pane, extra...)
			if rc == 0 || ran {
				t.Fatalf("started (rc=%d) %s", rc, stderr)
			}
			if strings.Contains(stderr, fakeSecret) {
				t.Error("the value reached stderr")
			}
			if !strings.Contains(stderr, "the agent was not started") {
				t.Errorf("refusal does not say the agent was not started: %q", stderr)
			}
		})
	}
}

// EC-1: the dir must be the real dir, 0700, not a symlink to it, and a file
// that is a symlink is refused.
func TestSecretDirAndFileShape(t *testing.T) {
	home, dir := secretHome(t, testPane, "CURSOR_API_KEY", 0o600)
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if rc, _, _, ran := runSecret(t, "cursor", home, testPane, "--secret-env", "CURSOR_API_KEY", "--secret-dir", dir); rc == 0 || ran {
		t.Error("a 0750 secret dir was accepted")
	}

	home, dir = secretHome(t, testPane, "CURSOR_API_KEY", 0o600)
	real := filepath.Join(home, "elsewhere")
	if err := os.Rename(dir, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, dir); err != nil {
		t.Fatal(err)
	}
	if rc, _, _, ran := runSecret(t, "cursor", home, testPane, "--secret-env", "CURSOR_API_KEY", "--secret-dir", dir); rc == 0 || ran {
		t.Error("a pane dir that is a symlink was accepted")
	}

	home, dir = secretHome(t, testPane, "OTHER", 0o600)
	if err := os.Symlink(filepath.Join(dir, "OTHER"), filepath.Join(dir, "CURSOR_API_KEY")); err != nil {
		t.Fatal(err)
	}
	if rc, _, _, ran := runSecret(t, "cursor", home, testPane, "--secret-env", "CURSOR_API_KEY", "--secret-dir", dir); rc == 0 || ran {
		t.Error("a secret file that is a symlink was accepted")
	}

	home, dir = secretHome(t, testPane, "OTHER", 0o600)
	if rc, _, _, ran := runSecret(t, "cursor", home, testPane, "--secret-env", "CURSOR_API_KEY", "--secret-dir", dir); rc == 0 || ran {
		t.Error("a missing secret file was accepted")
	}

	// Half-specified is a usage error, never a launch without the key.
	home, _ = secretHome(t, testPane, "CURSOR_API_KEY", 0o600)
	if rc, _, _, ran := runSecret(t, "cursor", home, testPane, "--secret-env", "CURSOR_API_KEY"); rc == 0 || ran {
		t.Error("--secret-env without --secret-dir was accepted")
	}
}

// Merge with N3-CX: the secret flags and other exec-clean flag pairs reach the
// exec-clean branch together, and the static fallback gets none of them.
func TestTypedLineSecretKeepsOtherFlags(t *testing.T) {
	old := Binary()
	SetBinaryForTest("/opt/rysh/bin/rysh")
	t.Cleanup(func() { SetBinaryForTest(old) })
	line := TypedLineSecret(OpenCode, "", "opencode", []string{"CURSOR_API_KEY"}, "/h/d", "--opencode-server", "/h/x")
	first, rest, _ := strings.Cut(line, " || ")
	if !strings.Contains(first, "--secret-env 'CURSOR_API_KEY' --secret-dir '/h/d' --opencode-server '/h/x' -- opencode") {
		t.Fatalf("exec-clean branch: %s", first)
	}
	if strings.Contains(rest, "--secret") || strings.Contains(rest, "--opencode-server") {
		t.Errorf("the fallback carries exec-clean flags: %s", rest)
	}
	if got := TypedLineSecret(OpenCode, "", "opencode", nil, "", "--opencode-server", "/h/x"); strings.Contains(got, "--secret") || !strings.Contains(got, "--opencode-server '/h/x'") {
		t.Errorf("no names: %s", got)
	}
}
