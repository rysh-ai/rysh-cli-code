// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// T3 (b1): ##acp --sandbox. rysh's ACP client stays on the host; only the
// agent runs in the sandbox, through exec-clean --agent acp --sandbox.

func TestACPLaunchArgsTakeSandboxFlagsBeforeTheAgentOnly(t *testing.T) {
	for _, tc := range []struct {
		in      []string
		rest    string
		profile string
		no      bool
	}{
		{[]string{"--sandbox", "box", "kiro-cli", "acp"}, "kiro-cli acp", "box", false},
		{[]string{"--sandbox=box", "agy", "acp"}, "agy acp", "box", false},
		{[]string{"new", "--sandbox", "box", "agy", "acp"}, "new agy acp", "box", false},
		{[]string{"--no-sandbox", "kiro-cli", "acp"}, "kiro-cli acp", "", true},
		{[]string{"kiro-cli", "acp"}, "kiro-cli acp", "", false},
	} {
		rest, profile, no, err := acpLaunchArgs(tc.in)
		if err != nil || strings.Join(rest, " ") != tc.rest || profile != tc.profile || no != tc.no {
			t.Errorf("%v = %v %q %v %v", tc.in, rest, profile, no, err)
		}
	}
	for _, bad := range [][]string{
		{"kiro-cli", "acp", "--sandbox", "box"}, // after the agent: refused, never passed to it
		{"--sandbox"},
		{"--sandbox", "box", "--sandbox", "b2", "agy"},
		{"--sandbox", "../x", "agy"},
		{"--sandbox", "box", "--no-sandbox", "agy"},
	} {
		if _, _, _, err := acpLaunchArgs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestACPSandboxedLineRunsOnlyTheAgentInTheSandbox(t *testing.T) {
	// Absolute on the host OS: the line refuses a relative directory, and
	// "/w" is not absolute on Windows (G10 f030df4c).
	rd, ws, r, sd := wintest.AbsPath("/r/.rysh"), wintest.AbsPath("/w"), wintest.AbsPath("/r"), wintest.AbsPath("/s")
	line := simpleAgentCommand(nativeAgentSpec{Kind: nativeAgentACP, Args: "kiro-cli acp", Sandbox: "box", SandboxRyshDir: rd, Workspace: ws})
	acp := strings.Index(line, " acp -- ")
	inner := strings.Index(line, "exec-clean --agent acp --sandbox")
	if acp < 0 || inner < acp || !strings.Contains(line[inner:], "-- kiro-cli acp") || !pathInLine(line, rd) || !pathInLine(line, ws) {
		t.Fatalf("line = %s", line)
	}
	for name, s := range map[string]nativeAgentSpec{
		"secret-env": {Kind: nativeAgentACP, Args: "kiro-cli acp", Sandbox: "box", SandboxRyshDir: r, Workspace: ws, SecretEnv: []string{"CURSOR_API_KEY"}, SecretDir: sd},
		"no dir":     {Kind: nativeAgentACP, Args: "kiro-cli acp", Sandbox: "box", SandboxRyshDir: r},
		"no rysh":    {Kind: nativeAgentACP, Args: "kiro-cli acp", Sandbox: "box", Workspace: ws},
		"grok":       {Kind: nativeAgentGrok, Sandbox: "box", SandboxRyshDir: r, Workspace: ws},
	} {
		if got := simpleAgentCommand(s); strings.Contains(got, "exec-clean") {
			t.Errorf("%s started something: %s", name, got)
		}
	}
}

// pathInLine finds a directory in a shell line as written, in forward
// slashes, or with its backslashes in their any-shell spelling (Windows).
func pathInLine(line, p string) bool {
	return strings.Contains(line, p) || strings.Contains(line, filepath.ToSlash(p)) ||
		strings.Contains(line, strings.Trim(shellQuoteAnyShell(p), "'"))
}

func TestACPRestoreKeepsItsSandbox(t *testing.T) {
	rd, ws := wintest.AbsPath("/r/.rysh"), wintest.AbsPath("/w")
	run := func(meta map[string]string, pol nativeSandboxPolicy) string {
		m := map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentACP, metaAgentCwd: ws, metaAgentArgs: "kiro-cli acp"}
		for k, v := range meta {
			m[k] = v
		}
		d, _, _ := nativeResumePlanWith([]ansaPane{{ID: "pane-a", Meta: m}},
			func(string) (string, error) { return "", nil },
			func(string) bool { return true }, nil, pol)
		if len(d) != 1 {
			t.Fatalf("deliveries = %+v", d)
		}
		return d[0].Command
	}
	if c := run(map[string]string{metaAgentSandbox: "box", metaAgentSandboxDir: rd}, nativeSandboxPolicy{}); !strings.Contains(c, "exec-clean --agent acp --sandbox") {
		t.Errorf("stamped restore = %s", c)
	}
	if c := run(nil, nativeSandboxPolicy{RyshDir: rd, Settings: sandbox.Settings{Required: true, Default: "box"}}); !strings.Contains(c, "exec-clean --agent acp --sandbox") {
		t.Errorf("required-default restore = %s", c)
	}
	if c := run(nil, nativeSandboxPolicy{Settings: sandbox.Settings{Required: true}}); strings.Contains(c, "exec-clean") {
		t.Errorf("required with no default restored: %s", c)
	}
	if c := run(nil, nativeSandboxPolicy{}); strings.Contains(c, "--sandbox") || !strings.Contains(c, "exec-clean") {
		t.Errorf("plain restore = %s", c)
	}
	g := ansaPane{ID: "pane-g", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentGrok, metaAgentCwd: ws, metaAgentSandbox: "box"}}
	d, _, _ := nativeResumePlanWith([]ansaPane{g}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil, nativeSandboxPolicy{})
	if len(d) != 1 || strings.Contains(d[0].Command, "exec-clean") {
		t.Errorf("a sandbox-stamped grok came back: %+v", d)
	}
}

func TestACPSandboxLaunchRefusesAnUnknownProfile(t *testing.T) {
	w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
	var out strings.Builder
	err := w.handleNativeAgentCommand(&out, "pane-1", nativeAgentACP, []string{"--sandbox", "nope", "kiro-cli", "acp"})
	if err == nil || !strings.Contains(out.String(), "nothing was started") {
		t.Errorf("err=%v\n%s", err, out.String())
	}
	out.Reset()
	if err := w.handleNativeAgentCommand(&out, "pane-1", nativeAgentACP, []string{"kiro-cli", "acp", "--sandbox", "box"}); err == nil {
		t.Errorf("a --sandbox after the agent command was accepted:\n%s", out.String())
	}
}
