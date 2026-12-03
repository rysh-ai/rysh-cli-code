// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// secret_env.go — E1-CX (design out/founder-tools-e1cx-secret-env-design.md,
// security-lead ledger 487). `--secret-env NAME --secret-dir DIR` hands one
// allow-listed provider key to a direct-exec agent. The daemon writes the
// value to a one-shot 0600 file DIR/NAME; exec-clean checks the dir is exactly
// $HOME/.rysh/agent-secrets/<its own RYSH_PANE> (EC-1), reads the file,
// removes it and sets NAME, replacing any inherited value. Every message names
// the variable only, never a value. Any problem refuses the launch.

// secretEnvAllowed is the per-kind allow list. Claude takes its account file
// (account.go). Codex and opencode join only once the proxy-profile check
// shows they honour their *_BASE_URL through the governance proxy (EC-2).
var secretEnvAllowed = map[Kind][]string{
	Cursor: {"CURSOR_API_KEY"},
}

// AgentSecretsDir is the root of the per-pane one-shot secret dirs under home.
func AgentSecretsDir(home string) string {
	return filepath.Join(home, ".rysh", "agent-secrets")
}

// paneIDPattern is what a pane id may look like here: no separators, no dots.
var paneIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

const secretRefused = "(the agent was not started)"

// SecretEnvAllowed reports whether exec-clean hands name to kind.
func SecretEnvAllowed(kind Kind, name string) bool { return secretEnvAllowedFor(kind, name) }

// SecretEnvAllowedAny reports whether name is handed to any kind.
func SecretEnvAllowedAny(name string) bool {
	for k := range secretEnvAllowed {
		if secretEnvAllowedFor(k, name) {
			return true
		}
	}
	return false
}

// PaneSecretDir is the one-shot dir for pane under home, the only dir
// exec-clean accepts from that pane (EC-1).
func PaneSecretDir(home, pane string) (string, error) {
	if !paneIDPattern.MatchString(pane) {
		return "", errors.New("not a pane id")
	}
	if home == "" || !filepath.IsAbs(home) {
		return "", errors.New("HOME is not an absolute path")
	}
	return filepath.Join(AgentSecretsDir(home), pane), nil
}

func secretEnvAllowedFor(kind Kind, name string) bool {
	for _, n := range secretEnvAllowed[kind] {
		if n == name {
			return true
		}
	}
	return false
}

// checkSecretDir is EC-1: dir resolves to exactly the pane's own dir, which is
// a real directory (not a symlink), mode 0700, owned by this user.
func checkSecretDir(dir string, env []string) (string, error) {
	pane := envValue(env, "RYSH_PANE")
	if !paneIDPattern.MatchString(pane) {
		return "", errors.New("RYSH_PANE is missing or is not a pane id")
	}
	want, err := PaneSecretDir(envValue(env, "HOME"), pane)
	if err != nil {
		return "", err
	}
	lfi, err := os.Lstat(want)
	if err != nil {
		return "", fmt.Errorf("this pane has no secret dir: %w", err)
	}
	if !lfi.IsDir() {
		return "", errors.New("this pane's secret dir is not a directory (a symlink?)")
	}
	if lfi.Mode().Perm() != 0o700 {
		return "", fmt.Errorf("this pane's secret dir has mode %o, not 700", lfi.Mode().Perm())
	}
	if !ownedByMe(lfi) {
		return "", errors.New("this pane's secret dir is not owned by this user")
	}
	gotReal, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("--secret-dir: %w", err)
	}
	wantReal, err := filepath.EvalSymlinks(want)
	if err != nil {
		return "", err
	}
	if gotReal != wantReal {
		return "", errors.New("--secret-dir is not this pane's own secret dir")
	}
	return want, nil
}

// readSecretFile reads and removes dir/name with the account file's checks:
// a regular file (never a symlink), unchanged between Lstat and open, owned by
// this user, no group or other bits, at most 64 KiB.
func readSecretFile(dir, name string) (string, error) {
	path := filepath.Join(dir, name)
	lfi, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("%s: no one-shot file for it", name)
	}
	if !lfi.Mode().IsRegular() {
		return "", fmt.Errorf("%s: the one-shot file is not a regular file (a symlink?)", name)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	if !os.SameFile(lfi, fi) {
		return "", fmt.Errorf("%s: the one-shot file changed while it was being opened", name)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s: the one-shot file is readable by others (mode %o)", name, fi.Mode().Perm())
	}
	if !ownedByMe(fi) {
		return "", fmt.Errorf("%s: the one-shot file is not owned by this user", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	// One shot: removed before the exec, whatever follows.
	if err := os.Remove(path); err != nil {
		return "", fmt.Errorf("%s: the one-shot file could not be removed: %w", name, err)
	}
	v := strings.TrimSpace(string(data))
	if v == "" {
		return "", fmt.Errorf("%s: the one-shot file is empty", name)
	}
	return v, nil
}

// applySecretEnv sets each named secret in env for kind, or returns an error
// that names variables only. denied is the workspace policy's env deny.
func applySecretEnv(kind Kind, names []string, dir string, env []string, denied func(string) bool) ([]string, error) {
	if err := SecretEnvSupported(); err != nil {
		return nil, err
	}
	for _, n := range names {
		if !secretEnvAllowedFor(kind, n) {
			return nil, fmt.Errorf("%s is not a key exec-clean hands to %s", n, kind)
		}
		if denied(n) {
			return nil, fmt.Errorf("the workspace policy removes %s", n)
		}
	}
	real, err := checkSecretDir(dir, env)
	if err != nil {
		return nil, err
	}
	set := map[string]string{}
	for _, n := range names {
		v, err := readSecretFile(real, n)
		if err != nil {
			return nil, err
		}
		set[n] = v
	}
	out := make([]string, 0, len(env)+len(set))
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); set[k] == "" {
			out = append(out, kv)
		}
	}
	for _, n := range names {
		if v, ok := set[n]; ok {
			out = append(out, n+"="+v)
			delete(set, n)
		}
	}
	return out, nil
}
