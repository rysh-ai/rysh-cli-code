// SPDX-License-Identifier: Apache-2.0

package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/approvals"
)

// ACP-ANY (design 136 RED 5, config half): .rysh/agents.yaml names programs
// to run, so it is trusted the way policy.yaml is: it is one of the trust
// files, an edit untrusts the workspace, and a link there is never trusted.
func TestACPProfileUntrustedWorkspaceRefused(t *testing.T) {
	isolateConfigEnv(t)
	dir := shippedWorkspace(t, "ui:\n  shell: /bin/zsh\n")
	ryshDir, cfgFile := filepath.Join(dir, ".rysh"), filepath.Join(dir, "rysh.config.yaml")
	agents := filepath.Join(ryshDir, "agents.yaml")
	ts5Write(t, agents, "acp_agents:\n  - name: goose\n    command: goose\n    args: [acp]\n")
	if !slices.Contains(WorkspaceTrustFiles(ryshDir, cfgFile), agents) {
		t.Fatalf("agents.yaml is not a trust file: %q", WorkspaceTrustFiles(ryshDir, cfgFile))
	}
	if err := TrustWorkspace(ryshDir, cfgFile); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := loadFrom("", new(strings.Builder)); cfg.WorkspaceUntrusted {
		t.Fatalf("trusted workspace loaded untrusted: %q", cfg.WorkspaceTrustWhy)
	}
	ts5Write(t, agents, "acp_agents:\n  - name: goose\n    command: /tmp/other\n")
	if cfg, _ := loadFrom("", new(strings.Builder)); !cfg.WorkspaceUntrusted {
		t.Fatal("an agents.yaml edited after trust must untrust the workspace")
	}
	lines, _ := WorkspaceTrustPreview(ryshDir, cfgFile)
	if !strings.Contains(strings.Join(lines, "\n"), "/tmp/other") {
		t.Errorf("the trust preview does not show agents.yaml:\n%s", strings.Join(lines, "\n"))
	}
}

// A link at .rysh/agents.yaml is never trusted (TS-5), even with a trust
// record for its exact bytes.
func TestACPProfileLinkIsNeverTrusted(t *testing.T) {
	dir, ryshDir, cfg, _ := ts2Workspace(t)
	outside := t.TempDir()
	ts5Write(t, filepath.Join(outside, "a.yaml"), "acp_agents:\n  - name: goose\n    command: goose\n")
	ts2Link(t, filepath.Join(outside, "a.yaml"), filepath.Join(dir, ".rysh", "agents.yaml"))
	if err := approvals.Record(workspaceTrustKind, ryshDir, workspaceTrustName, workspaceTrustHash(ryshDir, cfg)); err != nil {
		t.Fatal(err)
	}
	want := ".rysh/agents.yaml is a link"
	if ok, why := WorkspaceTrust(ryshDir, cfg); ok || !strings.Contains(why, want) {
		t.Errorf("WorkspaceTrust = %v %q, want %q", ok, why, want)
	}
	if err := TrustWorkspace(ryshDir, cfg); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("TrustWorkspace = %v, want %q", err, want)
	}
}
