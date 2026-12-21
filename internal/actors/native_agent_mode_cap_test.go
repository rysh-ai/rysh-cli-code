// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// MODE-CAP (T3-REST G1, rysh-0.2.30): an org policy can require a sandbox for
// every agent launch (managed.agents.sandbox: required). It is refused before
// the pane is probed (no transport here: a launch that got further would
// panic), and the refusal names the org key, so the user knows sandbox.yaml
// cannot lift it.
func TestOrgSandboxRequiredRefusesAnUnsandboxedLaunch(t *testing.T) {
	w := managedAgentsWorkspace(t, "managed:\n  agents:\n    sandbox: required\n")
	w.cfg.RyshDir = t.TempDir()
	for _, c := range []struct {
		kind string
		args []string
	}{
		{nativeAgentClaude, []string{"--no-sandbox"}},
		{nativeAgentCodex, []string{"--no-sandbox"}},
		{nativeAgentCursor, []string{"--no-sandbox"}},
		{nativeAgentACP, []string{"--no-sandbox", "kiro-cli", "acp"}},
		// OpenCode does not run in a rysh sandbox, so it does not start at all.
		{nativeAgentOpenCode, nil},
	} {
		var out strings.Builder
		err := w.handleNativeAgentCommand(&out, "p1", c.kind, c.args)
		text := out.String()
		if err == nil || !strings.Contains(text, "managed.agents.sandbox") || !strings.Contains(text, "nothing was started") {
			t.Errorf("##%s %v: err %v\n%s", c.kind, c.args, err, text)
		}
	}
}

func TestOrgSandboxFold(t *testing.T) {
	req := policy.ManagedRules{AgentsSandboxRequired: true}
	got, err := orgSandboxFold(sandbox.Settings{Default: "dev"}, nil, req)
	if err != nil || !got.Required || got.Default != "dev" || got.RequiredBy != orgSandboxRequiredBy {
		t.Fatalf("org required: %+v %v", got, err)
	}
	if !strings.Contains(got.RequiredReason(), "managed.agents.sandbox") {
		t.Fatalf("reason = %q", got.RequiredReason())
	}
	// sandbox.yaml required and the org: the org is named.
	if got, _ := orgSandboxFold(sandbox.Settings{Required: true}, nil, req); got.RequiredBy != orgSandboxRequiredBy {
		t.Fatalf("both: %+v", got)
	}
	// Not managed: sandbox.yaml decides, as before.
	if got, err := orgSandboxFold(sandbox.Settings{Default: "dev"}, nil, policy.ManagedRules{}); err != nil || got.Required || got.RequiredBy != "" {
		t.Fatalf("unmanaged: %+v %v", got, err)
	}
	if got, _ := orgSandboxFold(sandbox.Settings{Required: true}, nil, policy.ManagedRules{}); !got.Required || got.RequiredReason() != "sandbox.yaml: required: true" {
		t.Fatalf("sandbox.yaml only: %+v", got)
	}
	// Fail closed: a sandbox.yaml or a policy that does not load is an error.
	if _, err := orgSandboxFold(sandbox.Settings{}, errors.New("bad yaml"), policy.ManagedRules{}); err == nil || err.Error() != "bad yaml" {
		t.Fatalf("settings error = %v", err)
	}
	if _, err := orgSandboxFold(sandbox.Settings{}, nil, policy.ManagedRules{Err: errors.New("bad org")}); err == nil || !strings.Contains(err.Error(), "bad org") {
		t.Fatalf("policy error = %v", err)
	}
}

func TestAgentSandboxSettingsReadsTheOrgPolicy(t *testing.T) {
	w := managedAgentsWorkspace(t, "managed:\n  agents:\n    sandbox: required\n")
	w.cfg.RyshDir = t.TempDir()
	set, err := w.agentSandboxSettings()
	if err != nil || !set.Required || set.RequiredBy != orgSandboxRequiredBy {
		t.Fatalf("org required: %+v %v", set, err)
	}
	// A plain ##claude with no profile anywhere is refused, naming the org key.
	if _, err := resolveNativeAgentSandbox("", false, "", set, nil); err == nil || !strings.Contains(err.Error(), "managed.agents.sandbox") {
		t.Fatalf("plain launch = %v", err)
	}
	bad := managedAgentsWorkspace(t, "managed:\n  agents:\n    sandbox: yes\n")
	bad.cfg.RyshDir = t.TempDir()
	if _, err := bad.agentSandboxSettings(); err == nil {
		t.Fatal("a policy that did not load gave settings")
	}
	off := managedAgentsWorkspace(t, "managed:\n  default_model: claude-sonnet-5-5\n")
	off.cfg.RyshDir = t.TempDir()
	if set, err := off.agentSandboxSettings(); err != nil || set.Required {
		t.Fatalf("unmanaged: %+v %v", set, err)
	}
}

// A restore under the org key does not bring back an unsandboxed agent.
func TestOrgSandboxRequiredRestore(t *testing.T) {
	w := managedAgentsWorkspace(t, "managed:\n  agents:\n    sandbox: required\n")
	w.cfg.RyshDir = t.TempDir()
	set, err := w.agentSandboxSettings()
	if err != nil {
		t.Fatal(err)
	}
	p := ansaPane{ID: "pane-c", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentCursor, metaAgentCwd: "/w"}}
	d, _, _ := nativeResumePlanWith([]ansaPane{p}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil,
		nativeSandboxPolicy{RyshDir: w.cfg.RyshDir, Settings: set})
	if len(d) != 1 || strings.Contains(d[0].Command, "cursor-agent --continue") || !strings.Contains(d[0].Command, "requires a sandbox") {
		t.Fatalf("org-required restore = %+v", d)
	}
}

func TestParentSandboxFold(t *testing.T) {
	boxed := map[string]string{metaAgentSandbox: "dev"}
	got := parentSandboxFold(sandbox.Settings{}, "pane-parent", boxed)
	if !got.Required || !strings.Contains(got.RequiredReason(), "pane-parent") {
		t.Fatalf("sandboxed parent: %+v", got)
	}
	// The child is refused unsandboxed, and may still name its own profile.
	if _, err := resolveNativeAgentSandbox("", true, "", got, nil); err == nil || !strings.Contains(err.Error(), "parent agent pane pane-parent") {
		t.Fatalf("--no-sandbox child = %v", err)
	}
	if _, err := resolveNativeAgentSandbox("", false, "", got, nil); err == nil {
		t.Fatal("a child with no profile started unsandboxed")
	}
	if p, err := resolveNativeAgentSandbox("other", false, "", got, nil); err != nil || p != "other" {
		t.Fatalf("--sandbox other = %q %v", p, err)
	}
	withDefault := parentSandboxFold(sandbox.Settings{Default: "dflt"}, "pane-parent", boxed)
	if p, err := resolveNativeAgentSandbox("", false, "", withDefault, nil); err != nil || p != "dflt" {
		t.Fatalf("workspace default = %q %v", p, err)
	}
	// No cap: no parent, an unsandboxed parent, a parent that is gone.
	for name, c := range map[string]struct {
		parent string
		meta   map[string]string
	}{
		"no parent":   {"", boxed},
		"unsandboxed": {"pane-parent", map[string]string{metaAgentKind: nativeAgentClaude}},
		"blank stamp": {"pane-parent", map[string]string{metaAgentSandbox: "  "}},
		"parent gone": {"pane-parent", nil},
	} {
		if got := parentSandboxFold(sandbox.Settings{}, c.parent, c.meta); got.Required {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// A reason already in force stays the one named.
	org := sandbox.Settings{Required: true, RequiredBy: orgSandboxRequiredBy}
	if got := parentSandboxFold(org, "pane-parent", boxed); got.RequiredBy != orgSandboxRequiredBy {
		t.Fatalf("org reason replaced: %+v", got)
	}
}

// Every agent launch and restore reads the folded settings: a site that read
// sandbox.yaml alone would start an agent the org key refuses.
func TestNoAgentSiteReadsSandboxSettingsAlone(t *testing.T) {
	for name, src := range actorSourceFiles(t) {
		if name == "native_agent_mode_cap.go" {
			continue
		}
		if strings.Contains(src, "sandbox.LoadSettings(") {
			t.Errorf("%s reads sandbox.LoadSettings; use w.agentSandboxSettings()", name)
		}
	}
}

// A workspace sandbox.yaml cannot loosen the org key (security-lead F0): it
// lives in the session's rysh dir, the org file does not.
func TestWorkspaceSandboxYAMLCannotLoosenTheOrgKey(t *testing.T) {
	w := managedAgentsWorkspace(t, "managed:\n  agents:\n    sandbox: required\n")
	w.cfg.RyshDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(w.cfg.RyshDir, sandbox.FileName), []byte("required: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	set, err := w.agentSandboxSettings()
	if err != nil || !set.Required || set.RequiredBy != orgSandboxRequiredBy {
		t.Fatalf("sandbox.yaml required: false loosened the org key: %+v %v", set, err)
	}
	if _, err := resolveNativeAgentSandbox("", true, "", set, nil); err == nil || !strings.Contains(err.Error(), "managed.agents.sandbox") {
		t.Fatalf("--no-sandbox under required: false = %v", err)
	}
}
