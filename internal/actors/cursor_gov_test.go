// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// CURSOR-GOV (new_roadmap/16 ADE-G1): Cursor's agent sends its model calls to
// Cursor, which no proxy setting can change, so rysh governs the pane: a
// sandboxed ##cursor runs under exec-clean, whose hook stops what the policy
// refuses, and Cursor's own approvals stay on. ##agents says plainly what is
// and is not governed.

func TestCursorSandboxedLaunchLine(t *testing.T) {
	line := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentCursor, Sandbox: "m", SandboxRyshDir: "/r/.rysh", Workspace: "/w"})
	for _, want := range []string{" exec-clean --agent cursor --sandbox ", " --rysh-dir ", "/r/.rysh", " --workspace ", "/w", "cursor-agent"} {
		if !strings.Contains(line, want) {
			t.Errorf("sandboxed ##cursor line lacks %q:\n%s", want, line)
		}
	}
	// Approvals stay on in a governed pane: rysh adds no --force there.
	for _, not := range []string{"--force", "not started", "sandbox yet"} {
		if strings.Contains(line, not) {
			t.Errorf("sandboxed ##cursor line has %q:\n%s", not, line)
		}
	}
	// The user's own approval flag is still theirs.
	if own := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentCursor, Args: "--force", Sandbox: "m", SandboxRyshDir: "/r/.rysh", Workspace: "/w"}); !strings.Contains(own, "cursor-agent --force") {
		t.Errorf("a typed --force was dropped:\n%s", own)
	}
	// Unsandboxed ##cursor is unchanged.
	if plain := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentCursor}); !strings.Contains(plain, "cursor-agent --force") || strings.Contains(plain, "--sandbox") {
		t.Errorf("plain ##cursor line changed:\n%s", plain)
	}
}

func TestCursorSandboxedPaneResumesSandboxed(t *testing.T) {
	p := ansaPane{ID: "pane-c", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentCursor, metaAgentCwd: "/w",
		metaAgentSandbox: "m", metaAgentSandboxDir: "/r/.rysh"}}
	d, _, _ := nativeResumePlanWith([]ansaPane{p}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil, nativeSandboxPolicy{})
	if len(d) != 1 {
		t.Fatalf("deliveries = %+v", d)
	}
	c := d[0].Command
	if !strings.Contains(c, " exec-clean --agent cursor --sandbox ") || !strings.Contains(c, "cursor-agent --continue") || strings.Contains(c, "--force") {
		t.Errorf("a sandboxed cursor pane came back as:\n%s", c)
	}
	// A workspace that requires a sandbox gets its default profile, never an
	// unsandboxed cursor.
	u := ansaPane{ID: "pane-u", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentCursor, metaAgentCwd: "/w"}}
	d, _, _ = nativeResumePlanWith([]ansaPane{u}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil,
		nativeSandboxPolicy{RyshDir: "/r/.rysh", Settings: sandbox.Settings{Default: "dev", Required: true}})
	if len(d) != 1 || !strings.Contains(d[0].Command, " exec-clean --agent cursor --sandbox ") || !strings.Contains(d[0].Command, "dev") {
		t.Errorf("sandbox-required cursor resume = %+v", d)
	}
}

// ##cursor --sandbox <profile> is rysh's sandbox; a profile that does not
// resolve is refused before the pane is probed (no transport here: a launch
// that got further would panic).
func TestCursorLaunchTakesRyshSandboxFlag(t *testing.T) {
	w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
	var out strings.Builder
	err := w.handleNativeAgentCommand(&out, "pane-1", nativeAgentCursor, []string{"--sandbox", "nope"})
	if err == nil || !strings.Contains(out.String(), "nope") || strings.Contains(out.String(), "not supported for ##cursor") || !strings.Contains(out.String(), "nothing was started") {
		t.Errorf("##cursor --sandbox nope: err=%v\n%s", err, out.String())
	}
}

func TestAgentsTreeSaysWhatCursorGovernanceCovers(t *testing.T) {
	plain := ansaPane{ID: "pane-p", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentCursor}}
	boxed := ansaPane{ID: "pane-s", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentCursor, metaAgentSandbox: "m", metaAgentSandboxDir: "/r/.rysh"}}
	claude := ansaPane{ID: "pane-c", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentClaude}}
	var out strings.Builder
	writeAgentTree(&out, []ansaPane{plain, boxed, claude}, func(string) (string, error) { return "", nil })
	lines := map[string]string{}
	for _, l := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			lines[f[0]] = l
		}
	}
	for _, id := range []string{"pane-p", "pane-s"} {
		if !strings.Contains(lines[id], "model calls not metered") {
			t.Errorf("%s: no metering label: %q", id, lines[id])
		}
	}
	if !strings.Contains(lines["pane-p"], "commands not checked") || !strings.Contains(lines["pane-p"], "##cursor --sandbox") {
		t.Errorf("an unsandboxed cursor pane does not say its commands go unchecked: %q", lines["pane-p"])
	}
	if !strings.Contains(lines["pane-s"], "commands checked by rysh policy") {
		t.Errorf("a sandboxed cursor pane does not say its commands are checked: %q", lines["pane-s"])
	}
	if strings.Contains(lines["pane-c"], "not metered") {
		t.Errorf("a claude pane got the cursor label: %q", lines["pane-c"])
	}
}
