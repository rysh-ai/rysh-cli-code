// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"slices"
	"strings"
	"testing"
)

// T3-1b (c): Pi, Muse Code and fx are kinds.

func TestParseKindT3b(t *testing.T) {
	for in, want := range map[string]Kind{"pi": Pi, "muse": Muse, "fx": Fx} {
		if k, ok := ParseKind(in); !ok || k != want {
			t.Errorf("ParseKind(%q) = %q, %v", in, k, ok)
		}
	}
	for _, bad := range []string{"pi-coding-agent", "muse-code", "fx-agent"} {
		if _, ok := ParseKind(bad); ok {
			t.Errorf("%q parsed as a kind", bad)
		}
	}
}

func TestFilterT3bKeepsOnlyEachAgentsOwnKey(t *testing.T) {
	env := []string{"ANTHROPIC_API_KEY=x", "OPENAI_API_KEY=x", "XAI_API_KEY=x", "META_API_KEY=x",
		"AI_GATEWAY_API_KEY=x", "VERCEL_OIDC_TOKEN=x", "GH_TOKEN=x", "AWS_ACCESS_KEY_ID=x",
		"PI_CODING_AGENT_DIR=/p", "FX_HOME=/f", "PATH=/bin"}
	has := func(out []string, name string) bool {
		return slices.ContainsFunc(out, func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
	}
	keys := []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "XAI_API_KEY", "META_API_KEY", "AI_GATEWAY_API_KEY", "VERCEL_OIDC_TOKEN", "GH_TOKEN", "AWS_ACCESS_KEY_ID"}
	// Pi reads ~35 providers' keys (pi-mono docs/providers.md) and signs in
	// with /login: keeping them would hand every provider key to it.
	p := Filter(env, Pi)
	for _, n := range keys {
		if has(p, n) {
			t.Errorf("pi kept %s", n)
		}
	}
	if !has(p, "PI_CODING_AGENT_DIR") || !has(p, "PATH") {
		t.Errorf("pi env = %v", p)
	}
	// dev.meta.ai/docs/muse-code/auth: META_API_KEY, then a stored key, then a browser login.
	m := Filter(env, Muse)
	for _, n := range keys {
		if has(m, n) != (n == "META_API_KEY") {
			t.Errorf("muse %s kept=%v", n, has(m, n))
		}
	}
	// fx.sh/docs/configure-fx/configuration: AI_GATEWAY_API_KEY; VERCEL_OIDC_TOKEN
	// is a wider Vercel credential and passes only by ##pane secret-env.
	f := Filter(env, Fx)
	for _, n := range keys {
		if has(f, n) != (n == "AI_GATEWAY_API_KEY") {
			t.Errorf("fx %s kept=%v", n, has(f, n))
		}
	}
	if !has(f, "FX_HOME") {
		t.Errorf("fx env = %v", f)
	}
	for _, k := range []Kind{Claude, Codex, OpenCode, Cursor, Grok, Kiro, Antigravity, ACP} {
		if has(Filter(env, k), "META_API_KEY") || has(Filter(env, k), "AI_GATEWAY_API_KEY") {
			t.Errorf("%s kept a T3-1b key", k)
		}
	}
}

// A parent shell must not loosen an agent's approvals behind the user's back:
// MUSE_PERMISSION_PROFILE_FAIL_OPEN=1 (dev.meta.ai/docs/muse-code/permissions)
// and FX_PERMISSION_MODE=full-access (fx.sh configuration). Exact names, so
// the static env -u paths drop them too.
func TestApprovalLooseningNamesAreDroppedForEveryAgent(t *testing.T) {
	env := []string{"MUSE_PERMISSION_PROFILE_FAIL_OPEN=1", "FX_PERMISSION_MODE=full-access", "PATH=/bin"}
	for _, k := range []Kind{Claude, Codex, OpenCode, Cursor, Grok, Kiro, Antigravity, ACP, Pi, Muse, Fx} {
		for _, kv := range Filter(env, k) {
			if !strings.HasPrefix(kv, "PATH=") {
				t.Errorf("%s kept %s", k, kv)
			}
		}
	}
	static := StaticNames()
	for _, n := range []string{"MUSE_PERMISSION_PROFILE_FAIL_OPEN", "FX_PERMISSION_MODE"} {
		if !slices.Contains(static, n) {
			t.Errorf("%s is not in the static env -u list", n)
		}
	}
}
