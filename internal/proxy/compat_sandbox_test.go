// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"path/filepath"
	"strings"
	"testing"
)

// The hosted sandbox image installs claude-code under /opt/agents: rysh-server
// deploy/sandbox/rootfs/usr/local/lib/rysh-sandbox/agent-install.sh puts each
// agent at /opt/agents/<name> and links its bin into /usr/local/bin, and
// deploy/sandbox/agents.json names claude's binary
// node_modules/@anthropic-ai/claude-code-linux-{npmarch}/claude, npmarch x64 or
// arm64. Unidentified, the sandbox's own claude was "unverified:claude", which
// the SH-1 share relay (rysh-server sandbox_web_share.go fleetAgentPrograms)
// does not count as an agent pane, so a sharee could never steer it (SH-1 dev
// proof r3, 2026-12-18).

// sandboxRoot maps /opt/agents, and only it, into a temp dir.
func sandboxRoot(t *testing.T) (string, rootFunc) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(base, "opt-agents")
	return fake, func(pattern string) (string, bool) {
		if pattern == "/opt/agents" || strings.HasPrefix(pattern, "/opt/agents/") {
			return filepath.FromSlash(fake + strings.TrimPrefix(pattern, "/opt/agents")), true
		}
		return "", false
	}
}

func TestIdentifyCLI_SandboxAgentClaudeIsIdentified(t *testing.T) {
	for _, arch := range []string{"x64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			identityHome(t, nil)
			opt, root := sandboxRoot(t)
			bin := place(t, filepath.Join(opt, "claude-code", "node_modules", "@anthropic-ai", "claude-code-linux-"+arch, "claude"))
			if got, ok := identifyCLI(bin, []string{"claude"}, root); !ok || got != "claude" {
				t.Fatalf("identified as %q, %v; want \"claude\", true", got, ok)
			}
		})
	}
}

// Beside the sandbox layout: not identified.
func TestIdentifyCLI_SandboxAgentLookAlikesAreNotIdentified(t *testing.T) {
	for name, rel := range map[string]string{
		"another agent's dir":        "codex/node_modules/@anthropic-ai/claude-code-linux-x64/claude",
		"a darwin platform package":  "claude-code/node_modules/@anthropic-ai/claude-code-darwin-arm64/claude",
		"a musl platform package":    "claude-code/node_modules/@anthropic-ai/claude-code-linux-x64-musl/claude",
		"a copy one level deeper":    "claude-code/node_modules/@anthropic-ai/claude-code-linux-x64/bin/claude",
		"a copy at the agent's root": "claude-code/claude",
		"a look-alike package":       "claude-code/node_modules/@anthropic-ai/claude-code-linux-x64-fork/claude",
	} {
		t.Run(name, func(t *testing.T) {
			identityHome(t, nil)
			opt, root := sandboxRoot(t)
			bin := place(t, filepath.Join(opt, rel))
			if got, ok := identifyCLI(bin, []string{"claude"}, root); ok {
				t.Fatalf("identified as %q; want not identified", got)
			}
		})
	}
}
