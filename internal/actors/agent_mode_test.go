// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// SC-E7: per-pane plan / effort / model, mapped per harness to documented flags only.

func TestAgentModeFlagsPerHarness(t *testing.T) {
	for _, c := range []struct {
		kind string
		m    agentMode
		want []string
	}{
		{nativeAgentClaude, agentMode{Plan: true, Effort: "high", Model: "claude-opus-5-5"}, []string{"--permission-mode", "plan", "--effort", "high", "--model", "claude-opus-5-5"}},
		{nativeAgentClaude, agentMode{Effort: "max"}, []string{"--effort", "max"}},
		{nativeAgentCodex, agentMode{Effort: "low", Model: "gpt-5"}, []string{"-c", "model_reasoning_effort=low", "-m", "gpt-5"}},
		{nativeAgentCursor, agentMode{Plan: true, Model: "gpt-5"}, []string{"--mode=plan", "--model", "gpt-5"}},
		{nativeAgentClaude, agentMode{}, nil},
	} {
		got, err := agentModeFlags(c.kind, c.m)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s %+v = %v, %v; want %v", c.kind, c.m, got, err, c.want)
		}
	}
	for _, c := range []struct {
		kind string
		m    agentMode
	}{
		{nativeAgentClaude, agentMode{Effort: "turbo"}},
		{nativeAgentCodex, agentMode{Plan: true}},
		{nativeAgentCodex, agentMode{Effort: "max"}},
		{nativeAgentCursor, agentMode{Effort: "high"}},
		{nativeAgentOpenCode, agentMode{Plan: true}},
		{nativeAgentOpenCode, agentMode{Model: "x"}},
		{nativeAgentClaude, agentMode{Model: "-oops"}},
		{nativeAgentClaude, agentMode{Model: "a b"}},
	} {
		if _, err := agentModeFlags(c.kind, c.m); err == nil || !strings.Contains(err.Error(), c.kind) {
			t.Errorf("%s %+v accepted (or the refusal does not name the harness): %v", c.kind, c.m, err)
		}
	}
}

func TestUserFlagsWinOverPaneMode(t *testing.T) {
	got := mergeModeArgs([]string{"--permission-mode", "plan", "--model", "a"}, "--model b --verbose")
	if got != "--permission-mode plan --model b --verbose" {
		t.Errorf("merged = %q", got)
	}
	if got := mergeModeArgs([]string{"--permission-mode", "plan"}, "--permission-mode=manual"); got != "--permission-mode=manual" {
		t.Errorf("a user's own permission mode lost: %q", got)
	}
	if got := mergeModeArgs([]string{"-c", "model_reasoning_effort=low"}, "-c model_reasoning_effort=high"); strings.Count(got, "model_reasoning_effort") != 1 || !strings.Contains(got, "=high") {
		t.Errorf("codex effort override = %q", got)
	}
}

func TestModeReachesLaunchAndResumeLines(t *testing.T) {
	launch := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, Mode: agentMode{Plan: true, Effort: "high"}})
	if !strings.Contains(launch, "--permission-mode plan") || !strings.Contains(launch, "--effort high") || strings.Contains(launch, claudeAutonomyFlag) {
		t.Errorf("claude plan launch = %q (plan must replace the autonomy default)", launch)
	}
	cur := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentCursor, Mode: agentMode{Plan: true}, Resume: true})
	if !strings.Contains(cur, "--mode=plan") || strings.Contains(cur, "--force") {
		t.Errorf("cursor plan resume = %q", cur)
	}
	p := ansaPane{ID: "0f0f0f0f-1111-2222-3333-444444444444", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentClaude, metaAgentModePlan: "1", metaAgentEffort: "low"}}
	deliveries, _, _ := nativeResumePlan([]ansaPane{p}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil)
	if len(deliveries) != 1 || !strings.Contains(deliveries[0].Command, "--permission-mode plan") || !strings.Contains(deliveries[0].Command, "--effort low") {
		t.Errorf("resume lost the pane mode: %+v", deliveries)
	}
}

// SC-E7: editable repository action prompts.
func TestActionPrompts(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"review", "create-pr", "fix-errors", "resolve-conflicts"} {
		text, err := loadActionPrompt(dir, name)
		if err != nil || strings.TrimSpace(text) == "" {
			t.Fatalf("%s default: %q %v", name, text, err)
		}
	}
	p := filepath.Join(dir, "actions", "review.md")
	if err := os.WriteFile(p, []byte("my review of {branch} in {pane}"), 0o644); err != nil {
		t.Fatal(err)
	}
	text, _ := loadActionPrompt(dir, "review")
	if text != "my review of {branch} in {pane}" {
		t.Errorf("the user's edit was replaced: %q", text)
	}
	if got := fillActionPrompt(text, map[string]string{"branch": "feat-x", "pane": "p1"}); got != "my review of feat-x in p1" {
		t.Errorf("filled = %q", got)
	}
	if err := os.WriteFile(p, []byte("  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadActionPrompt(dir, "review"); err == nil {
		t.Error("an emptied prompt was accepted (or silently replaced)")
	}
	if _, err := loadActionPrompt(dir, "../escape"); err == nil {
		t.Error("an unknown action name was accepted")
	}
}
