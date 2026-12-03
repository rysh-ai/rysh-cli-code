// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"slices"
	"strings"
	"testing"
)

// T3-1: grok, kiro, antigravity and the generic acp client are kinds.

func TestParseKindT3(t *testing.T) {
	for in, want := range map[string]Kind{"grok": Grok, "kiro": Kiro, "antigravity": Antigravity, "acp": ACP} {
		if k, ok := ParseKind(in); !ok || k != want {
			t.Errorf("ParseKind(%q) = %q, %v", in, k, ok)
		}
	}
	for _, bad := range []string{"agy", "kiro-cli", "grok-cli"} {
		if _, ok := ParseKind(bad); ok {
			t.Errorf("%q parsed as a kind", bad)
		}
	}
}

func TestFilterT3KeepsOnlyEachAgentsOwnKey(t *testing.T) {
	env := []string{"XAI_API_KEY=x", "KIRO_API_KEY=x", "GEMINI_API_KEY=x", "ANTHROPIC_API_KEY=x",
		"GH_TOKEN=x", "AWS_ACCESS_KEY_ID=x", "GROK_HOME=/g", "KIRO_HOME=/k", "PATH=/bin"}
	has := func(out []string, name string) bool {
		return slices.ContainsFunc(out, func(kv string) bool { return len(kv) > len(name) && kv[:len(name)+1] == name+"=" })
	}
	g := Filter(env, Grok)
	if !has(g, "XAI_API_KEY") || !has(g, "GROK_HOME") || has(g, "KIRO_API_KEY") || has(g, "ANTHROPIC_API_KEY") || has(g, "GH_TOKEN") || !has(g, "PATH") {
		t.Errorf("grok env = %v", g)
	}
	k := Filter(env, Kiro)
	if !has(k, "KIRO_API_KEY") || !has(k, "KIRO_HOME") || has(k, "XAI_API_KEY") || has(k, "AWS_ACCESS_KEY_ID") {
		t.Errorf("kiro env = %v", k)
	}
	// GEMINI_API_KEY stays an exact DENY (root-0349): an Antigravity pane that
	// runs on a key gets it by ##pane secret-env, never from the shell.
	a := Filter(env, Antigravity)
	if has(a, "GEMINI_API_KEY") || has(a, "XAI_API_KEY") || has(a, "GH_TOKEN") {
		t.Errorf("antigravity env = %v", a)
	}
	// The generic ACP client runs an agent rysh does not know: no KEEP at all.
	c := Filter(env, ACP)
	for _, n := range []string{"XAI_API_KEY", "KIRO_API_KEY", "GEMINI_API_KEY", "ANTHROPIC_API_KEY", "GH_TOKEN", "AWS_ACCESS_KEY_ID"} {
		if has(c, n) {
			t.Errorf("acp kept %s: %v", n, c)
		}
	}
	if has(Filter(env, Claude), "XAI_API_KEY") || has(Filter(env, Cursor), "KIRO_API_KEY") {
		t.Error("an older kind kept a T3 key")
	}
}

// GROK_DEPLOYMENT_KEY is a grok credential (x.ai/cli/install.sh: "Auth:
// GROK_DEPLOYMENT_KEY (takes precedence) or ~/.grok/auth.json"). It ends in
// _KEY, which no pattern covers on purpose, so it needs an exact name: no
// agent keeps it, grok included (its runtime use is not documented, and a key
// that beats auth.json would undo the no-auth GROK_HOME of a governed pane).
func TestGrokDeploymentKeyIsDroppedForEveryAgent(t *testing.T) {
	env := []string{"GROK_DEPLOYMENT_KEY=x", "PATH=/bin"}
	for _, k := range []Kind{Claude, Codex, OpenCode, Cursor, Grok, Kiro, Antigravity, ACP} {
		for _, kv := range Filter(env, k) {
			if strings.HasPrefix(kv, "GROK_DEPLOYMENT_KEY=") {
				t.Errorf("%s kept GROK_DEPLOYMENT_KEY", k)
			}
		}
	}
}
