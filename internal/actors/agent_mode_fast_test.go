// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// E7-CORE: per-pane fast mode, documented settings only.
//   - claude: the fastMode settings key (code.claude.com/docs/en/settings-reference),
//     in the one inline --settings claude takes, merged into the hooks bridge.
//   - codex: service_tier="fast" with features.fast_mode=true
//     (developers.openai.com/codex/speed).
//   - cursor, opencode: no documented fast switch, refused naming the CLI.

func TestAgentModeFastFlags(t *testing.T) {
	got, err := agentModeFlags(nativeAgentCodex, agentMode{Fast: true})
	want := []string{"-c", "service_tier=fast", "-c", "features.fast_mode=true"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("codex fast = %v, %v; want %v", got, err, want)
	}
	// claude's fast mode is a settings key, not a flag: no flag here, no error.
	if got, err := agentModeFlags(nativeAgentClaude, agentMode{Fast: true}); err != nil || len(got) != 0 {
		t.Fatalf("claude fast flags = %v, %v", got, err)
	}
	for _, k := range []string{nativeAgentCursor, nativeAgentOpenCode} {
		if _, err := agentModeFlags(k, agentMode{Fast: true}); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("%s fast accepted (or the refusal does not name it): %v", k, err)
		}
	}
	if (agentMode{Fast: true}).empty() {
		t.Error("a fast-only mode counts as empty")
	}
}

func TestCodexUserServiceTierWins(t *testing.T) {
	got := mergeModeArgs([]string{"-c", "service_tier=fast", "-c", "features.fast_mode=true"}, "-c service_tier=flex")
	if strings.Count(got, "service_tier=") != 1 || !strings.Contains(got, "service_tier=flex") {
		t.Errorf("a user's own service tier lost: %q", got)
	}
	if got := mergeModeArgs([]string{"-c", "service_tier=fast", "-c", "features.fast_mode=true"}, "-c features.fast_mode=false"); strings.Count(got, "features.fast_mode=") != 1 || !strings.Contains(got, "=false") {
		t.Errorf("a user's own fast_mode feature lost: %q", got)
	}
}

// inlineSettings returns the JSON of the --settings '<json>' argument in line.
func inlineSettings(t *testing.T, line string) map[string]any {
	t.Helper()
	i := strings.Index(line, "--settings '")
	if i < 0 {
		t.Fatalf("no inline --settings in %q", line)
	}
	rest := line[i+len("--settings '"):]
	j := strings.Index(rest, "'")
	if j < 0 {
		t.Fatalf("unterminated --settings in %q", line)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(rest[:j]), &m); err != nil {
		t.Fatalf("--settings is not JSON (%v): %q", err, rest[:j])
	}
	return m
}

// firstBranch is the exec-clean branch of a typed agent line (the line holds
// the command twice: exec-clean, then the static fallback).
func firstBranch(line string) string {
	b, _, _ := strings.Cut(line, " || ")
	return b
}

func TestClaudeFastGoesIntoTheOneSettings(t *testing.T) {
	t.Cleanup(func() { setClaudeBridgeSettings(""); setClaudeBridgeBody(nil) })

	// No bridge: fast is a settings document of its own.
	setClaudeBridgeSettings("")
	setClaudeBridgeBody(nil)
	line := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: goodSID, Mode: agentMode{Fast: true}})
	if m := inlineSettings(t, line); m["fastMode"] != true || len(m) != 1 {
		t.Fatalf("no-bridge fast settings = %v (%s)", m, line)
	}

	// Bridge on: one --settings, the bridge's hooks plus fastMode, never the file path next to it.
	setClaudeBridgeSettings("/w/.rysh/generated/claude-hooks.json")
	setClaudeBridgeBody([]byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"rysh hook emit --event Stop"}]}]}}`))
	for _, resume := range []bool{false, true} {
		line = firstBranch(nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: goodSID, Resume: resume, Mode: agentMode{Fast: true}}))
		if strings.Count(line, "--settings") != 1 || strings.Contains(line, "claude-hooks.json") {
			t.Fatalf("resume=%v: want exactly one inline --settings: %s", resume, line)
		}
		m := inlineSettings(t, line)
		if m["fastMode"] != true || m["hooks"] == nil {
			t.Fatalf("resume=%v: merged settings = %v", resume, m)
		}
	}

	// Fast off: the bridge file as before.
	line = nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: goodSID})
	if !strings.Contains(line, "--settings '/w/.rysh/generated/claude-hooks.json'") || strings.Contains(line, "fastMode") {
		t.Fatalf("fast off changed the bridge line: %s", line)
	}

	// The user's own --settings wins: no second --settings, no fast.
	line = firstBranch(nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: goodSID, Args: "--settings /mine.json", Mode: agentMode{Fast: true}}))
	if strings.Count(line, "--settings") != 1 || strings.Contains(line, "fastMode") {
		t.Fatalf("user --settings must win: %s", line)
	}
}

func TestFastModeFromMetaAndResume(t *testing.T) {
	m := agentModeFromMeta(func(k string) string { return map[string]string{metaAgentModeFast: "1"}[k] })
	if !m.Fast {
		t.Fatal("agent.mode.fast=1 not read")
	}
	p := ansaPane{ID: "0f0f0f0f-1111-2222-3333-444444444444", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentCodex, metaAgentModeFast: "1"}}
	deliveries, _, _ := nativeResumePlan([]ansaPane{p}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil)
	if len(deliveries) != 1 || !strings.Contains(deliveries[0].Command, "service_tier=fast") {
		t.Errorf("codex resume lost fast: %+v", deliveries)
	}
}

// A plan-first claude keeps its gate's one inline --settings and gains
// fastMode in it; the hook command survives unescaped.
func TestPlanFirstClaudeFastKeepsTheGate(t *testing.T) {
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	setClaudeBridgeSettings("/w/.rysh/generated/claude-hooks.json")
	t.Cleanup(func() { setClaudeBridgeSettings("") })
	for _, resume := range []bool{false, true} {
		s := gated("claude", "", resume)
		s.Mode.Fast = true
		// The gate's hook command holds " || " itself, so cut at the branch
		// boundary, not at firstBranch's first " || ".
		line, _, _ := strings.Cut(nativeAgentCommand(s), " || test -x ")
		if strings.Count(line, "--settings") != 1 || !strings.Contains(line, "--permission-mode plan") {
			t.Fatalf("resume=%v: want the gate and one --settings: %s", resume, line)
		}
		if !strings.Contains(line, "--plan-first || exit 2") {
			t.Fatalf("resume=%v: the gate's hook command changed: %s", resume, line)
		}
		// '\'' is a quote inside the '…' argument; as \u0027 it stays JSON.
		m := inlineSettings(t, strings.ReplaceAll(line, `'\''`, `\u0027`))
		if m["fastMode"] != true || m["hooks"] == nil || m["disableAllHooks"] != false {
			t.Fatalf("resume=%v: settings = %v", resume, m)
		}
	}
	// Fast off: the gate's document exactly as before.
	if line := nativeAgentCommand(gated("claude", "", false)); strings.Contains(line, "fastMode") {
		t.Fatalf("fast off added fastMode: %s", line)
	}
}
