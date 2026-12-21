// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// ORG-POLICY a (out/rysh-sprint-0.2.28-impl.md, web design out/web-org-policy-design.md):
// managed.agents.allowed lists the agent pane kinds a workspace may start. It is
// read from the org file only, like every managed key; absent means "not
// managed", an empty list means "no agent may start".

func TestAgentsAllowedRefusesOtherPaneType(t *testing.T) {
	r := Merge(LoadOrg(orgFile(t, "managed:\n  agents:\n    allowed: [codex, claude]\n")), Load(t.TempDir())).ManagedRules()
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if !reflect.DeepEqual(r.AgentsAllowed, []string{"claude", "codex"}) {
		t.Fatalf("AgentsAllowed = %v", r.AgentsAllowed)
	}
	if !strings.Contains(strings.Join(r.Keys, ","), "agents.allowed") {
		t.Fatalf("keys = %v", r.Keys)
	}
	for kind, want := range map[string]bool{"claude": true, "codex": true, "cursor": false, "acp": false, "opencode": false, "": false} {
		if got := r.AgentAllowed(kind); got != want {
			t.Errorf("AgentAllowed(%q) = %v, want %v", kind, got, want)
		}
	}

	none := Merge(LoadOrg(orgFile(t, "managed:\n  agents:\n    allowed: []\n")), Load(t.TempDir())).ManagedRules()
	if none.Err != nil || none.AgentsAllowed == nil || none.AgentAllowed("claude") {
		t.Fatalf("an empty list must allow no agent: %+v", none)
	}

	unmanaged := Merge(LoadOrg(orgFile(t, "managed:\n  default_model: claude-sonnet-5-5\n")), Load(t.TempDir())).ManagedRules()
	if unmanaged.AgentsAllowed != nil || !unmanaged.AgentAllowed("cursor") {
		t.Fatalf("absent key must allow any agent: %+v", unmanaged)
	}
}

func TestAgentsAllowedFailsClosedOnBadPolicy(t *testing.T) {
	for name, body := range map[string]string{
		"scalar":      "managed:\n  agents:\n    allowed: claude\n",
		"bad kind":    "managed:\n  agents:\n    allowed: [\"Claude Code\"]\n",
		"path kind":   "managed:\n  agents:\n    allowed: [../claude]\n",
		"unknown key": "managed:\n  agents:\n    allowed: [claude]\n    blocked: [cursor]\n",
		"too many":    "managed:\n  agents:\n    allowed: [" + strings.TrimSuffix(strings.Repeat("a,", 65), ",") + "]\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := Merge(LoadOrg(orgFile(t, body)), Load(t.TempDir())).ManagedRules()
			if r.Err == nil {
				t.Fatalf("parsed: %+v", r)
			}
			if r.AgentAllowed("claude") {
				t.Fatal("a policy that did not load allowed an agent")
			}
		})
	}
}

func TestAgentsAllowedNeverFromTheProjectFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("managed:\n  agents:\n    allowed: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := Load(dir).ManagedRules()
	if r.AgentsAllowed != nil || !r.AgentAllowed("claude") {
		t.Fatalf("the project file's managed.agents was applied: %+v", r)
	}
}
