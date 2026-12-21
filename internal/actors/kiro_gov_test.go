// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// KIRO-GOV (ADAPTERS-REST part 2): kiro-cli sends its model calls to Kiro's
// service, so rysh governs the pane as it does Cursor's: a sandboxed ##kiro
// runs under exec-clean, whose hook stops what the policy refuses, and Kiro's
// own approvals stay on. Its model calls stay unmetered, so proxy strict
// still refuses it.

func TestKiroSandboxedLaunchLine(t *testing.T) {
	line := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentKiro, Sandbox: "m", SandboxRyshDir: "/r/.rysh", Workspace: "/w"})
	for _, want := range []string{" exec-clean --agent kiro --sandbox ", " --rysh-dir ", "/r/.rysh", " --workspace ", "/w", "kiro-cli"} {
		if !strings.Contains(line, want) {
			t.Errorf("sandboxed ##kiro line lacks %q:\n%s", want, line)
		}
	}
	for _, not := range []string{"--trust-all-tools", "not started", "sandbox yet"} {
		if strings.Contains(line, not) {
			t.Errorf("sandboxed ##kiro line has %q:\n%s", not, line)
		}
	}
	if own := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentKiro, Args: "--trust-all-tools", Sandbox: "m", SandboxRyshDir: "/r/.rysh", Workspace: "/w"}); !strings.Contains(own, "kiro-cli --trust-all-tools") {
		t.Errorf("a typed --trust-all-tools was dropped:\n%s", own)
	}
	if plain := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentKiro}); !strings.Contains(plain, "kiro-cli") || strings.Contains(plain, "--sandbox") {
		t.Errorf("plain ##kiro line changed:\n%s", plain)
	}
}

func TestKiroSandboxedPaneResumesSandboxed(t *testing.T) {
	p := ansaPane{ID: "pane-k", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentKiro, metaAgentCwd: "/w",
		metaAgentSandbox: "m", metaAgentSandboxDir: "/r/.rysh"}}
	d, _, _ := nativeResumePlanWith([]ansaPane{p}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil, nativeSandboxPolicy{})
	if len(d) != 1 {
		t.Fatalf("deliveries = %+v", d)
	}
	if c := d[0].Command; !strings.Contains(c, " exec-clean --agent kiro --sandbox ") || !strings.Contains(c, "kiro-cli --resume") {
		t.Errorf("a sandboxed kiro pane came back as:\n%s", c)
	}
	u := ansaPane{ID: "pane-u", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentKiro, metaAgentCwd: "/w"}}
	d, _, _ = nativeResumePlanWith([]ansaPane{u}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil,
		nativeSandboxPolicy{RyshDir: "/r/.rysh", Settings: sandbox.Settings{Default: "dev", Required: true}})
	if len(d) != 1 || !strings.Contains(d[0].Command, " exec-clean --agent kiro --sandbox ") || !strings.Contains(d[0].Command, "dev") {
		t.Errorf("sandbox-required kiro resume = %+v", d)
	}
	// Governed commands are not metered model calls: strict still refuses.
	d, _, _ = nativeResumePlanWith([]ansaPane{p}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil, nativeSandboxPolicy{ProxyStrict: true})
	if len(d) != 1 || strings.Contains(d[0].Command, "exec-clean") || !strings.Contains(d[0].Command, "strict") {
		t.Errorf("strict sandboxed kiro resume = %+v", d)
	}
}

func TestKiroLaunchTakesRyshSandboxFlag(t *testing.T) {
	w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
	var out strings.Builder
	err := w.handleNativeAgentCommand(&out, "pane-1", nativeAgentKiro, []string{"--sandbox", "nope"})
	if err == nil || !strings.Contains(out.String(), "nope") || strings.Contains(out.String(), "not supported for ##kiro") || !strings.Contains(out.String(), "nothing was started") {
		t.Errorf("##kiro --sandbox nope: err=%v\n%s", err, out.String())
	}
}

func TestAgentsTreeSaysWhatKiroGovernanceCovers(t *testing.T) {
	plain := ansaPane{ID: "pane-p", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentKiro}}
	boxed := ansaPane{ID: "pane-s", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentKiro, metaAgentSandbox: "m", metaAgentSandboxDir: "/r/.rysh"}}
	var out strings.Builder
	writeAgentTree(&out, []ansaPane{plain, boxed}, func(string) (string, error) { return "", nil })
	lines := map[string]string{}
	for _, l := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			lines[f[0]] = l
		}
	}
	if !strings.Contains(lines["pane-p"], "model calls not metered") || !strings.Contains(lines["pane-p"], "commands not checked") || !strings.Contains(lines["pane-p"], "##kiro --sandbox") {
		t.Errorf("unsandboxed kiro pane: %q", lines["pane-p"])
	}
	if !strings.Contains(lines["pane-s"], "model calls not metered") || !strings.Contains(lines["pane-s"], "commands checked by rysh policy") {
		t.Errorf("sandboxed kiro pane: %q", lines["pane-s"])
	}
}
