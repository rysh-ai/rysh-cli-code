// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
)

// agent_secret_env.go — E1-CX (design out/founder-tools-e1cx-secret-env-design.md,
// security-lead ledger 487, EC-3). `##pane secret-env NAME|off` stamps the
// pane: its next agent launch (and every resume) gets NAME, the pane's own
// ##secret, through exec-clean --secret-env. The daemon writes the value to
// a one-shot 0600 file in $HOME/.rysh/agent-secrets/<pane id> (dir 0700) just
// before it types the line, and only for a line with an exec-clean branch;
// exec-clean removes it before it execs. Whatever is left is removed 120 s
// later and when the pane closes. Names only in every message and log line.

const metaAgentSecretEnv = "agent.secret_env"

// agentSecretSweep is how long a one-shot file may wait for exec-clean.
var agentSecretSweep = 120 * time.Second

// agentSecretsHome is the home the one-shot dirs live under (a test seam).
var agentSecretsHome = os.UserHomeDir

// agentSecretNames reads the pane's stamped names.
func agentSecretNames(meta func(string) string) []string {
	var out []string
	for _, n := range strings.Split(meta(metaAgentSecretEnv), ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func agentPaneSecretDir(paneID string) (string, error) {
	home, err := agentSecretsHome()
	if err != nil {
		return "", err
	}
	return agentenv.PaneSecretDir(home, paneID)
}

// stageAgentSecrets writes the one-shot files for a launch of kind in paneID
// and returns the dir for the typed line. "" with no error when the pane asks
// for nothing. An error names variables only; the caller does not start the
// agent.
func (w *WorkspaceActor) stageAgentSecrets(paneID, kind string, names []string) (string, error) {
	if len(names) == 0 {
		return "", nil
	}
	if err := agentenv.SecretEnvSupported(); err != nil {
		return "", err
	}
	if agentenv.Binary() == "" {
		// EC-3: no exec-clean branch on the line, so nothing is written.
		return "", errors.New("this rysh cannot find its own binary, so no exec-clean line can carry a secret")
	}
	if w.policy != nil && w.policy.SecretEnvOff {
		return "", errors.New("the policy turns secret-env off (agents: secret_env: false)")
	}
	for _, n := range names {
		if !agentenv.SecretEnvAllowed(agentenv.Kind(kind), n) {
			return "", fmt.Errorf("%s is not a key rysh hands to %s", n, kind)
		}
	}
	if w.secrets == nil {
		return "", errors.New("this workspace has no secret store")
	}
	chain := w.secretScopeChain(paneID)
	vals := make([]string, len(names))
	scopes := make([]string, len(names))
	for i, n := range names {
		// The store only: the process environment is never a source.
		v, _, sc, ok := w.secrets.getLayeredScoped(chain, n)
		if !ok || strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("no ##secret %s in this pane's scope", n)
		}
		vals[i], scopes[i] = v, sc
	}
	dir, err := agentPaneSecretDir(paneID)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("the pane's secret dir could not be made: %w", err)
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return "", errors.New("the pane's secret dir is not a directory (a symlink?)")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	for i, n := range names {
		if err := writeAgentSecretFile(dir, n, vals[i]); err != nil {
			removeAgentSecretFiles(dir, names)
			return "", fmt.Errorf("%s: the one-shot file could not be written: %w", n, err)
		}
		slog.Info("secret-env", "pane", paneID, "agent", kind, "name", n, "scope", scopes[i])
	}
	time.AfterFunc(agentSecretSweep, func() { removeAgentSecretFiles(dir, names) })
	return dir, nil
}

// writeAgentSecretFile writes dir/name 0600, atomically by rename.
func writeAgentSecretFile(dir, name, value string) error {
	f, err := os.CreateTemp(dir, ".secret-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.WriteString(value); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, name))
}

// removeAgentSecretFiles removes what exec-clean did not take; names only.
func removeAgentSecretFiles(dir string, names []string) {
	for _, n := range names {
		if err := os.Remove(filepath.Join(dir, n)); err == nil {
			slog.Info("secret-env: removed an unused one-shot file", "name", n)
		}
	}
}

// dropAgentSecretDir is the pane-close sweep.
func dropAgentSecretDir(paneID string) {
	dir, err := agentPaneSecretDir(paneID)
	if err != nil {
		return
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return
	}
	_ = os.RemoveAll(dir)
}

// handlePaneSecretEnv is `##pane secret-env <NAME>[,<NAME>…]|off`.
func (w *WorkspaceActor) handlePaneSecretEnv(out *strings.Builder, paneID string, args []string) {
	fail := func(format string, a ...any) {
		m := fmt.Sprintf(format, a...)
		fmt.Fprintf(out, "##pane secret-env: %s\n", m)
		w.failRysh("##pane secret-env: %s", m)
	}
	if len(args) != 1 {
		fail("usage: ##pane secret-env <NAME>|off (cursor: CURSOR_API_KEY)")
		return
	}
	if strings.EqualFold(args[0], "off") {
		_ = sendPaneMetaAsDaemon(w.pub, paneID, metaAgentSecretEnv, "")
		dropAgentSecretDir(paneID)
		fmt.Fprintln(out, "##pane secret-env: off; the next agent launch here gets no key from rysh")
		return
	}
	if w.policy != nil && w.policy.SecretEnvOff {
		fail("the policy turns secret-env off (agents: secret_env: false)")
		return
	}
	var names []string
	for _, n := range strings.Split(args[0], ",") {
		n = strings.TrimSpace(n)
		if !agentenv.SecretEnvAllowedAny(n) {
			fail("%s is not a key rysh hands to an agent (cursor: CURSOR_API_KEY; codex and opencode wait for the proxy-profile check)", n)
			return
		}
		names = append(names, n)
	}
	_ = sendPaneMetaAsDaemon(w.pub, paneID, metaAgentSecretEnv, strings.Join(names, ","))
	fmt.Fprintf(out, "##pane secret-env: the next agent launch here gets %s from this pane's ##secret (never typed, never in argv)\n", strings.Join(names, ", "))
}
