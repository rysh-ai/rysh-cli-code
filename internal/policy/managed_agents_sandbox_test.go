// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// MODE-CAP (T3-REST G1, rysh-0.2.30): managed.agents.sandbox: required makes
// every agent launch in the workspace sandboxed, as sandbox.yaml's
// required: true does, but from the org file, which no agent in the session
// can write. Like every managed key it is never read from the project file.

// agentsSandboxRequired reads the field by name, so this file builds before
// the field exists and fails there.
func agentsSandboxRequired(t *testing.T, r ManagedRules) bool {
	t.Helper()
	f := reflect.ValueOf(r).FieldByName("AgentsSandboxRequired")
	if !f.IsValid() || f.Kind() != reflect.Bool {
		t.Fatal("ManagedRules has no AgentsSandboxRequired bool")
	}
	return f.Bool()
}

func TestAgentsSandboxRequiredFromTheOrgFile(t *testing.T) {
	r := Merge(LoadOrg(orgFile(t, "managed:\n  agents:\n    sandbox: required\n")), Load(t.TempDir())).ManagedRules()
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if !agentsSandboxRequired(t, r) {
		t.Fatalf("sandbox: required not in force: %+v", r)
	}
	if !slices.Contains(r.Keys, "agents.sandbox") {
		t.Fatalf("keys = %v", r.Keys)
	}
	// It restricts how an agent runs, not which kind: every kind still starts.
	if r.AgentsAllowed != nil || !r.AgentAllowed("claude") {
		t.Fatalf("agents.sandbox changed the kind list: %+v", r)
	}

	both := Merge(LoadOrg(orgFile(t, "managed:\n  agents:\n    allowed: [claude]\n    sandbox: required\n")), Load(t.TempDir())).ManagedRules()
	if both.Err != nil || !agentsSandboxRequired(t, both) || !both.AgentAllowed("claude") || both.AgentAllowed("codex") {
		t.Fatalf("allowed + sandbox: %+v", both)
	}

	unmanaged := Merge(LoadOrg(orgFile(t, "managed:\n  agents:\n    allowed: [claude]\n")), Load(t.TempDir())).ManagedRules()
	if unmanaged.Err != nil || agentsSandboxRequired(t, unmanaged) || slices.Contains(unmanaged.Keys, "agents.sandbox") {
		t.Fatalf("absent key is in force: %+v", unmanaged)
	}
}

func TestAgentsSandboxBadValueFailsClosed(t *testing.T) {
	for name, body := range map[string]string{
		"yes":      "managed:\n  agents:\n    sandbox: yes\n",
		"optional": "managed:\n  agents:\n    sandbox: optional\n",
		"case":     "managed:\n  agents:\n    sandbox: Required\n",
		"list":     "managed:\n  agents:\n    sandbox: [required]\n",
		"mapping":  "managed:\n  agents:\n    sandbox:\n      required: true\n",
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

func TestAgentsSandboxNeverFromTheProjectFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("managed:\n  agents:\n    sandbox: required\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := Load(dir).ManagedRules()
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if agentsSandboxRequired(t, r) || !r.ProjectIgnored {
		t.Fatalf("the project file's managed.agents.sandbox was applied: %+v", r)
	}
}
