// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// T3-1: ##grok, ##kiro, ##antigravity and the generic ##acp client are native
// agent panes on the SC-E1 simple path.

var t3Kinds = []string{nativeAgentGrok, nativeAgentKiro, nativeAgentAntigravity, nativeAgentACP}

func TestNativeAgentKindKeepsT3Kinds(t *testing.T) {
	for _, k := range t3Kinds {
		if got := nativeAgentKind(k); got != k {
			t.Errorf("nativeAgentKind(%q) = %q", k, got)
		}
		if !isSimpleAgent(k) {
			t.Errorf("%s is not on the simple path", k)
		}
	}
}

func TestT3CommandLinesAddNoBypassFlag(t *testing.T) {
	for _, c := range []struct {
		kind, launch, resume string
		bypass               []string
	}{
		{nativeAgentGrok, "grok", "grok --continue", []string{"--always-approve", "--yolo", "bypassPermissions", "--dangerously-skip-permissions"}},
		{nativeAgentKiro, "kiro-cli", "kiro-cli --resume", []string{"--trust-all-tools", "--trust-tools"}},
		{nativeAgentAntigravity, "agy", "agy --continue", []string{"--dangerously-skip-permissions"}},
	} {
		launch := nativeAgentCommand(nativeAgentSpec{Kind: c.kind})
		resume := nativeAgentCommand(nativeAgentSpec{Kind: c.kind, Resume: true, Cwd: "/w"})
		if !strings.Contains(launch, " -- "+c.launch) && !strings.Contains(launch, " "+c.launch) {
			t.Errorf("%s launch = %q", c.kind, launch)
		}
		if strings.Contains(launch, c.resume) {
			t.Errorf("%s launch resumes: %q", c.kind, launch)
		}
		if !strings.Contains(resume, c.resume) || !strings.Contains(resume, "cd -- '/w'") {
			t.Errorf("%s resume = %q", c.kind, resume)
		}
		for _, line := range []string{launch, resume} {
			// No "full access" default (t3-common): the agent asks.
			for _, b := range c.bypass {
				if strings.Contains(line, b) {
					t.Errorf("%s line carries %s: %q", c.kind, b, line)
				}
			}
			if strings.Contains(line, "claude") {
				t.Errorf("%s line names claude: %q", c.kind, line)
			}
			if !strings.Contains(line, "AWS_ACCESS_KEY_ID") && !strings.Contains(line, "exec-clean --agent "+c.kind) {
				t.Errorf("%s not scrubbed: %q", c.kind, line)
			}
		}
		// The user's own approval choice is kept as typed.
		own := nativeAgentCommand(nativeAgentSpec{Kind: c.kind, Args: c.bypass[0]})
		if !strings.Contains(own, c.bypass[0]) {
			t.Errorf("%s dropped the user's own flag: %q", c.kind, own)
		}
		if note := nativeAgentApprovalNote(c.kind, ""); strings.HasPrefix(note, "off") || !strings.Contains(note, "asks") {
			t.Errorf("%s approval note = %q", c.kind, note)
		}
		if note := nativeAgentApprovalNote(c.kind, c.bypass[0]); !strings.HasPrefix(note, "yours") {
			t.Errorf("%s with %s: note = %q", c.kind, c.bypass[0], note)
		}
	}
}

func TestACPCommandLine(t *testing.T) {
	launch := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentACP, Args: "kiro-cli acp"})
	if !strings.Contains(launch, " acp -- kiro-cli acp") || !strings.Contains(launch, "exec-clean --agent acp") {
		t.Errorf("acp launch = %q", launch)
	}
	// No ACP session id is kept yet: a restore starts the agent again in its dir.
	resume := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentACP, Args: "kiro-cli acp", Resume: true, Cwd: "/w"})
	if !strings.Contains(resume, " acp -- kiro-cli acp") || !strings.Contains(resume, "cd -- '/w'") {
		t.Errorf("acp resume = %q", resume)
	}
	if empty := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentACP}); strings.Contains(empty, " acp --") {
		t.Errorf("an ##acp with no agent command must start nothing: %q", empty)
	}
	if note := nativeAgentApprovalNote(nativeAgentACP, ""); !strings.Contains(note, "asks") {
		t.Errorf("acp approval note = %q", note)
	}
}

func TestResumeSweepBringsBackT3PanesAsThemselves(t *testing.T) {
	for kind, want := range map[string]string{nativeAgentGrok: "grok --continue", nativeAgentKiro: "kiro-cli --resume", nativeAgentAntigravity: "agy --continue"} {
		p := ansaPane{ID: "pane-" + kind, Meta: map[string]string{metaAgentNative: "1", metaAgentKind: kind, metaAgentCwd: "/w"}}
		deliveries, _, _ := nativeResumePlan([]ansaPane{p},
			func(string) (string, error) { return "", nil },
			func(string) bool { return true }, nil)
		if len(deliveries) != 1 || !strings.Contains(deliveries[0].Command, want) || strings.Contains(deliveries[0].Command, "claude") {
			t.Errorf("%s resume = %+v", kind, deliveries)
		}
		deliveries, _, _ = nativeResumePlanWith([]ansaPane{p},
			func(string) (string, error) { return "", nil },
			func(string) bool { return true }, nil,
			nativeSandboxPolicy{Settings: sandbox.Settings{Default: "dev", Required: true}})
		if len(deliveries) != 1 || strings.Contains(deliveries[0].Command, want) {
			t.Errorf("%s sandbox-required resume = %+v", kind, deliveries)
		}
	}
}

func TestT3KindsRefuseRyshFlagsTheyDoNotSupport(t *testing.T) {
	for _, k := range t3Kinds {
		for _, args := range [][]string{{"--sandbox", "dev"}, {"--prompt-file", "x"}, {"--fresh-session"}} {
			if err := simpleAgentArgsCheck(k, args); err == nil {
				t.Errorf("%s %v accepted", k, args)
			}
		}
	}
}

// Refusals happen before the pane is probed: the actor has no transport, so a
// launch that got as far as the probe would panic.
func TestT3LaunchRefusals(t *testing.T) {
	strict := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
	strict.cfg.Proxy.Strict = true
	for _, k := range t3Kinds {
		var out strings.Builder
		args := []string{}
		if k == nativeAgentACP {
			args = []string{"kiro-cli", "acp"}
		}
		if err := strict.handleNativeAgentCommand(&out, "pane-1", k, args); err == nil {
			t.Errorf("##%s started under proxy strict", k)
		}
		if !strings.Contains(out.String(), "strict") || !strings.Contains(out.String(), "nothing was started") {
			t.Errorf("##%s strict refusal:\n%s", k, out.String())
		}
	}
	plain := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
	var out strings.Builder
	if err := plain.handleNativeAgentCommand(&out, "pane-1", nativeAgentACP, nil); err == nil || !strings.Contains(out.String(), "nothing was started") {
		t.Errorf("##acp with no command: err=%v\n%s", err, out.String())
	}
}

// A restore under proxy strict does not bring back an agent the proxy cannot
// govern; Cursor keeps its SC-E1 behaviour (strict stops it when seen).
func TestStrictResumeDoesNotRestartUngovernedT3Panes(t *testing.T) {
	for _, kind := range t3Kinds {
		p := ansaPane{ID: "pane-" + kind, Meta: map[string]string{metaAgentNative: "1", metaAgentKind: kind, metaAgentCwd: "/w", metaAgentArgs: "x acp"}}
		deliveries, _, _ := nativeResumePlanWith([]ansaPane{p},
			func(string) (string, error) { return "", nil },
			func(string) bool { return true }, nil,
			nativeSandboxPolicy{ProxyStrict: true})
		if len(deliveries) != 1 || !strings.Contains(deliveries[0].Command, "strict") || strings.Contains(deliveries[0].Command, "exec-clean") {
			t.Errorf("%s strict resume = %+v", kind, deliveries)
		}
	}
	p := ansaPane{ID: "pane-c", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentCursor, metaAgentCwd: "/w"}}
	deliveries, _, _ := nativeResumePlanWith([]ansaPane{p},
		func(string) (string, error) { return "", nil },
		func(string) bool { return true }, nil,
		nativeSandboxPolicy{ProxyStrict: true})
	if len(deliveries) != 1 || !strings.Contains(deliveries[0].Command, "cursor-agent --continue") {
		t.Errorf("cursor strict resume changed: %+v", deliveries)
	}
}

func TestT3ModeFlags(t *testing.T) {
	if f, err := agentModeFlags(nativeAgentKiro, agentMode{Model: "claude-sonnet-4", Effort: "high"}); err != nil || strings.Join(f, " ") != "--effort high --model claude-sonnet-4" {
		t.Errorf("kiro = %v, %v", f, err)
	}
	if f, err := agentModeFlags(nativeAgentAntigravity, agentMode{Model: "gemini-3-pro"}); err != nil || strings.Join(f, " ") != "--model gemini-3-pro" {
		t.Errorf("antigravity = %v, %v", f, err)
	}
	for _, k := range []string{nativeAgentGrok, nativeAgentACP} {
		if _, err := agentModeFlags(k, agentMode{Model: "m"}); err == nil {
			t.Errorf("%s took a model flag rysh has no source for", k)
		}
	}
}

// T3-1 (a): with the grok adapter on ([proxy] adapters = ["grok"]) the proxy
// governs grok, so strict mode starts and restores ##grok; without it strict
// still refuses and says how to turn the adapter on. Kiro, Antigravity and
// the ACP client have no adapter, so the grok one changes nothing for them.
func TestStrictGrokNeedsItsAdapter(t *testing.T) {
	w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
	w.cfg.Proxy.Strict = true
	if why := w.simpleAgentStrictBlock("pane-1", nativeAgentGrok); !strings.Contains(why, "[proxy] adapters") {
		t.Errorf("grok without its adapter: %q", why)
	}
	w.cfg.Proxy.Adapters = []string{"grok"}
	if why := w.simpleAgentStrictBlock("pane-1", nativeAgentGrok); why != "" {
		t.Errorf("grok with its adapter refused: %q", why)
	}
	for _, k := range []string{nativeAgentKiro, nativeAgentAntigravity, nativeAgentACP} {
		if w.simpleAgentStrictBlock("pane-1", k) == "" {
			t.Errorf("##%s allowed under strict by the grok adapter", k)
		}
	}
	w.cfg.Proxy.Strict = false
	w.cfg.Proxy.Adapters = nil
	if why := w.simpleAgentStrictBlock("pane-1", nativeAgentGrok); why != "" {
		t.Errorf("grok refused without strict: %q", why)
	}

	adapted := func(b string) bool { return b == "grok" }
	for kind, want := range map[string]string{nativeAgentGrok: "exec-clean", nativeAgentKiro: "strict"} {
		p := ansaPane{ID: "pane-" + kind, Meta: map[string]string{metaAgentNative: "1", metaAgentKind: kind, metaAgentCwd: "/w"}}
		deliveries, _, _ := nativeResumePlanWith([]ansaPane{p},
			func(string) (string, error) { return "", nil },
			func(string) bool { return true }, nil,
			nativeSandboxPolicy{ProxyStrict: true, ProxyAdapted: adapted})
		if len(deliveries) != 1 || !strings.Contains(deliveries[0].Command, want) {
			t.Errorf("%s strict resume with the grok adapter = %+v, want %q", kind, deliveries, want)
		}
	}
}
