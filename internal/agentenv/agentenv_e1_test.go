// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"slices"
	"testing"
)

func TestParseKindOpenCodeAndCursor(t *testing.T) {
	for in, want := range map[string]Kind{"opencode": OpenCode, "cursor": Cursor, "claude": Claude, "codex": Codex} {
		if k, ok := ParseKind(in); !ok || k != want {
			t.Errorf("ParseKind(%q) = %q, %v", in, k, ok)
		}
	}
	if _, ok := ParseKind("agent"); ok {
		t.Error(`"agent" parsed as a kind`)
	}
}

func TestFilterKeepsEachAgentsOwnLoginNamesOnly(t *testing.T) {
	env := []string{"CURSOR_API_KEY=x", "ANTHROPIC_API_KEY=x", "OPENAI_API_KEY=x", "GH_TOKEN=x", "AWS_ACCESS_KEY_ID=x", "PATH=/bin"}
	has := func(out []string, name string) bool {
		return slices.ContainsFunc(out, func(kv string) bool { return len(kv) > len(name) && kv[:len(name)+1] == name+"=" })
	}
	cur := Filter(env, Cursor)
	if !has(cur, "CURSOR_API_KEY") || has(cur, "ANTHROPIC_API_KEY") || has(cur, "GH_TOKEN") || has(cur, "AWS_ACCESS_KEY_ID") || !has(cur, "PATH") {
		t.Errorf("cursor env = %v", cur)
	}
	oc := Filter(env, OpenCode)
	if !has(oc, "ANTHROPIC_API_KEY") || !has(oc, "OPENAI_API_KEY") || has(oc, "CURSOR_API_KEY") || has(oc, "GH_TOKEN") {
		t.Errorf("opencode env = %v", oc)
	}
	if has(Filter(env, Claude), "CURSOR_API_KEY") {
		t.Error("claude kept the Cursor key")
	}
}
