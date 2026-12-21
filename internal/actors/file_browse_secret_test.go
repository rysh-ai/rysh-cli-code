// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// FS-1 (security-lead ledger 1137): /fs is rooted at the pane's folder with
// no deny list of its own, and the web login sits there: .rysh/web-auth.json
// holds the signing key and web-devices.json the approved device ids, so a
// device with the files scope could read both and mint a token for an
// approved control device. Browsing refuses the rysh login files, the
// devices registries, the control door's secret files and the sandbox's
// always-hidden paths, by name and through symlinks, and leaves them out of
// listings.
func TestFSBrowseRefusesTheLoginFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	root := filepath.Join(home, "proj")
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".rysh/web-auth.json", `{"secret":"k"}`)
	write(".rysh/web-devices.json", `{"devices":[]}`)
	write(".rysh/web/s1-auth.json", `{"secret":"k"}`)
	write(".rysh/web/s1-devices.json", `{}`)
	write(".rysh/policy.yaml", "fs: {}\n")
	write("notes.txt", "hello")
	if err := os.Symlink(filepath.Join(root, ".rysh", "web-auth.json"), filepath.Join(root, "innocent.json")); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{
		".rysh/web-auth.json", ".rysh/web-devices.json", ".rysh/web/s1-auth.json",
		".rysh/web/s1-devices.json", "innocent.json", "./.rysh/../.rysh/web-auth.json",
	} {
		if reply, code, msg := fsBrowseRoot(root, "read", p, 0, 0); code != "denied" {
			t.Errorf("read %s = %q %q (%v), want denied", p, code, msg, reply != nil)
		}
	}
	if _, code, _ := fsBrowseRoot(root, "list", ".rysh/web", 0, 0); code != "denied" {
		t.Errorf("list .rysh/web = %q, want denied", code)
	}
	if _, code, msg := fsBrowseRoot(root, "read", "notes.txt", 0, 0); code != "" {
		t.Fatalf("read notes.txt = %q %q, want ok", code, msg)
	}
	if _, code, msg := fsBrowseRoot(root, "read", ".rysh/policy.yaml", 0, 0); code != "" {
		t.Fatalf("read .rysh/policy.yaml = %q %q, want ok (only the login files are refused)", code, msg)
	}

	names := func(rel string) string {
		t.Helper()
		reply, code, msg := fsBrowseRoot(root, "list", rel, 0, 0)
		if code != "" {
			t.Fatalf("list %s = %q %q", rel, code, msg)
		}
		var out []string
		for _, e := range reply.(fsListReply).Entries {
			out = append(out, e.Name)
		}
		return strings.Join(out, ",")
	}
	if got := names(".rysh"); got != "policy.yaml" {
		t.Errorf("list .rysh = %s, want only policy.yaml", got)
	}
	if got := names("."); got != ".rysh,notes.txt" {
		t.Errorf("list . = %s, want .rysh,notes.txt (a symlink to the login is left out)", got)
	}
}

// A pane whose folder is the home directory, and a share that allows
// absolute paths, still cannot reach the sandbox's always-hidden paths or
// the control door's secret files.
func TestFSBrowseRefusesSensitiveAndControlSecretPaths(t *testing.T) {
	home := t.TempDir()
	// The deny list finds home with os.UserHomeDir, which reads USERPROFILE
	// on Windows: HOME alone left the fake home outside it (G10 f030df4c).
	wintest.SetHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", "")
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(home, ".ssh", "id_ed25519"),
		filepath.Join(home, ".rysh-run", "nats-4222.token"),
		filepath.Join(cfg, "rysh", "web-control", "ctl-abc"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(home, p)
		if _, code, _ := fsBrowseRoot(home, "read", rel, 0, 0); code != "denied" {
			t.Errorf("read %s from a home-rooted pane = %q, want denied", rel, code)
		}
		if _, _, code, _ := resolveSandboxedPath(home, p, true); code != "denied" {
			t.Errorf("absolute %s through a share = %q, want denied", rel, code)
		}
	}
}

// SS-1 (security-lead ledger 1182): rysh's own named-value secret stores are
// refused too, wherever they sit: the project's .rysh/secrets/<scope>/<NAME>
// and the home's .rysh/secrets and .rysh/agent-secrets. Policy denies secrets
// only when a user writes that rule, so the browser must not rely on it.
// Names compare without case and through symlinks, for read and for list.
func TestFSBrowseRefusesTheSecretStores(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	write := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(home, "proj")
	write(filepath.Join(root, ".rysh", "secrets", "dev", "API_KEY"), "v")
	write(filepath.Join(root, ".rysh", "policy.yaml"), "fs: {}\n")
	write(filepath.Join(home, ".rysh", "secrets", "user", "TOKEN"), "v")
	write(filepath.Join(home, ".rysh", "agent-secrets", "claude", "KEY"), "v")
	write(filepath.Join(home, ".rysh", "sessions", "s1.json"), `{"name":"s1"}`)
	if err := os.Symlink(filepath.Join(root, ".rysh", "secrets"), filepath.Join(root, "vault")); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{
		".rysh/secrets/dev/API_KEY", ".RYSH/Secrets/dev/API_KEY", "vault/dev/API_KEY",
		"./.rysh/../.rysh/secrets/dev/API_KEY",
	} {
		if _, code, msg := fsBrowseRoot(root, "read", p, 0, 0); code != "denied" {
			t.Errorf("read %s = %q %q, want denied", p, code, msg)
		}
	}
	for _, p := range []string{".rysh/secrets", ".rysh/secrets/dev", "vault"} {
		if _, code, _ := fsBrowseRoot(root, "list", p, 0, 0); code != "denied" {
			t.Errorf("list %s = %q, want denied", p, code)
		}
	}
	for _, p := range []string{".rysh/secrets/user/TOKEN", ".rysh/agent-secrets/claude/KEY", ".rysh/Agent-Secrets/claude/KEY"} {
		if _, code, msg := fsBrowseRoot(home, "read", p, 0, 0); code != "denied" {
			t.Errorf("read ~/%s from a home-rooted pane = %q %q, want denied", p, code, msg)
		}
	}
	for _, p := range []string{".rysh/secrets", ".rysh/agent-secrets"} {
		if _, code, _ := fsBrowseRoot(home, "list", p, 0, 0); code != "denied" {
			t.Errorf("list ~/%s = %q, want denied", p, code)
		}
	}
	// A session record holds no credential (session.Record: names, ports,
	// paths only; the control secret file's path, never the secret), so it
	// stays readable.
	if _, code, msg := fsBrowseRoot(home, "read", ".rysh/sessions/s1.json", 0, 0); code != "" {
		t.Errorf("read ~/.rysh/sessions/s1.json = %q %q, want ok", code, msg)
	}

	names := func(r, rel string) string {
		t.Helper()
		reply, code, msg := fsBrowseRoot(r, "list", rel, 0, 0)
		if code != "" {
			t.Fatalf("list %s = %q %q", rel, code, msg)
		}
		var out []string
		for _, e := range reply.(fsListReply).Entries {
			out = append(out, e.Name)
		}
		return strings.Join(out, ",")
	}
	if got := names(root, ".rysh"); got != "policy.yaml" {
		t.Errorf("list .rysh = %s, want only policy.yaml", got)
	}
	if got := names(root, "."); got != ".rysh" {
		t.Errorf("list . = %s, want .rysh (a symlink to the secret store is left out)", got)
	}
	if got := names(home, ".rysh"); got != "sessions" {
		t.Errorf("list ~/.rysh = %s, want only sessions", got)
	}
}
