// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// E7-CORE plan-first, P2 (out/e7-core-plan-first-design.md §2.2-2.4, §4): the
// gate is part of the launch line on every path that starts or resumes the
// pane's agent, and a launch that cannot carry it starts nothing.

const planFirstTestSID = "11111111-1111-4111-8111-111111111111"

func withPlanFirstSettings(t *testing.T, inline string) {
	t.Helper()
	prev := claudePlanFirstSettings()
	setClaudePlanFirstSettings(inline)
	t.Cleanup(func() { setClaudePlanFirstSettings(prev) })
}

func withManagedClaudeSettings(t *testing.T, paths ...string) {
	t.Helper()
	prev := managedClaudeSettingsPaths
	managedClaudeSettingsPaths = paths
	t.Cleanup(func() { managedClaudeSettingsPaths = prev })
}

const fakePlanFirstJSON = `{"disableAllHooks":false,"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"'/abs/rysh' hook emit --rysh-dir '/w/.rysh' --event PreToolUse --plan-first || exit 2","timeout":660}]}]}}`

func gated(kind, args string, resume bool) nativeAgentSpec {
	return nativeAgentSpec{Kind: kind, SessionID: planFirstTestSID, Args: args, Resume: resume, Mode: agentMode{PlanFirst: true}}
}

func TestPlanFirst_ModeFromMeta(t *testing.T) {
	m := func(kv map[string]string) agentMode {
		return agentModeFromMeta(func(k string) string { return kv[k] })
	}
	if !m(map[string]string{metaAgentPlanFirst: "1"}).PlanFirst {
		t.Fatal("plan_first 1 without an approval must gate")
	}
	if m(map[string]string{metaAgentPlanFirst: "1", metaAgentPlanApproved: "2026-11-22T17:30:00Z"}).PlanFirst {
		t.Fatal("an approved plan must not gate")
	}
	if m(map[string]string{}).PlanFirst || m(map[string]string{metaAgentPlanFirst: "yes"}).PlanFirst {
		t.Fatal("only plan_first 1 gates")
	}
}

func TestPlanFirst_ClaudeLineCarriesTheGate(t *testing.T) {
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	setClaudeBridgeSettings("/w/.rysh/generated/claude-hooks.json")
	t.Cleanup(func() { setClaudeBridgeSettings("") })
	for _, resume := range []bool{false, true} {
		line := nativeAgentCommand(gated("claude", "--model opus", resume))
		for _, want := range []string{"--permission-mode plan", "--plan-first", "disableAllHooks", "--model opus"} {
			if !strings.Contains(line, want) {
				t.Errorf("resume=%v: no %q in %s", resume, want, line)
			}
		}
		for _, bad := range []string{claudeAutonomyFlag, "claude-hooks.json"} {
			if strings.Contains(line, bad) {
				t.Errorf("resume=%v: a gated claude line carries %q: %s", resume, bad, line)
			}
		}
	}
	// The gate does not rest on the claude_bridge opt-in.
	setClaudeBridgeSettings("")
	if line := nativeAgentCommand(gated("claude", "", false)); !strings.Contains(line, "--plan-first") {
		t.Fatalf("bridge off: the gate is gone: %s", line)
	}
	// An approved pane gets the ordinary line back.
	if line := nativeAgentCommand(nativeAgentSpec{Kind: "claude", SessionID: planFirstTestSID}); strings.Contains(line, "--plan-first") || strings.Contains(line, "--permission-mode plan") {
		t.Fatalf("ungated line carries the gate: %s", line)
	}
}

func refused(line string) bool {
	return strings.Contains(line, "rysh: plan-first") && !strings.Contains(line, "claude --") &&
		!strings.Contains(line, "codex resume") && !strings.Contains(line, "-- codex")
}

func TestPlanFirst_ClaudeRefusals(t *testing.T) {
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	for _, args := range []string{
		"--dangerously-skip-permissions", "--allow-dangerously-skip-permissions",
		"--permission-mode default", "--permission-mode=acceptEdits",
		"--settings /mine.json", "--settings={}", "--bare", "--setting-sources user",
		"--setting-sources=project",
	} {
		if line := nativeAgentCommand(gated("claude", args, false)); !refused(line) {
			t.Errorf("%q: gated claude started: %s", args, line)
		}
	}
	s := gated("claude", "", false)
	s.Sandbox, s.SandboxRyshDir, s.Workspace = "strict", "/w/.rysh", "/w"
	if line := nativeAgentCommand(s); !refused(line) {
		t.Errorf("sandboxed gated claude started (it would have no bridge): %s", line)
	}
	setClaudePlanFirstSettings("")
	if line := nativeAgentCommand(gated("claude", "", false)); !refused(line) {
		t.Errorf("no plan-first settings, claude started anyway: %s", line)
	}
}

func TestPlanFirst_ManagedSettingsThatDropHooksRefuse(t *testing.T) {
	withPlanFirstSettings(t, fakePlanFirstJSON)
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, body := range map[string]string{
		"disable.json":    `{"disableAllHooks": true}`,
		"managed.json":    `{"allowManagedHooksOnly": true}`,
		"strict.json":     `{"strictPluginOnlyCustomization": {"hooks": true}}`,
		"broken.json":     `{"disableAllHooks": tru`,
		"not-object.json": `[1]`,
	} {
		withManagedClaudeSettings(t, write(name, body))
		if line := nativeAgentCommand(gated("claude", "", false)); !refused(line) {
			t.Errorf("%s: gated claude started: %s", name, line)
		}
	}
	unreadable := filepath.Join(dir, "a-dir.json")
	if err := os.Mkdir(unreadable, 0o755); err != nil {
		t.Fatal(err)
	}
	withManagedClaudeSettings(t, unreadable)
	if line := nativeAgentCommand(gated("claude", "", false)); !refused(line) {
		t.Errorf("unreadable managed settings: gated claude started: %s", line)
	}
	for name, body := range map[string]string{
		"harmless.json": `{"model": "opus", "disableAllHooks": false, "allowManagedHooksOnly": false}`,
	} {
		withManagedClaudeSettings(t, write(name, body), filepath.Join(dir, "missing.json"))
		if line := nativeAgentCommand(gated("claude", "", false)); refused(line) {
			t.Errorf("%s (+ a missing file): refused: %s", name, line)
		}
	}
}

func TestPlanFirst_CodexRunsReadOnlyUntilApproved(t *testing.T) {
	for _, resume := range []bool{false, true} {
		line := nativeAgentCommand(gated("codex", "-m gpt-5", resume))
		if !strings.Contains(line, "-s read-only -a never") || strings.Contains(line, codexAutonomyFlag) {
			t.Errorf("resume=%v: %s", resume, line)
		}
	}
	for _, args := range []string{
		"-s workspace-write", "--sandbox=danger-full-access", "-a on-request", "--ask-for-approval never",
		"--dangerously-bypass-approvals-and-sandbox", "--yolo", "--approve-for-me", "--not-so-yolo", "--full-auto",
		"-c sandbox_mode=workspace-write", `-c approval_policy="on-request"`, "-c sandbox_workspace_write.network_access=true",
	} {
		if line := nativeAgentCommand(gated("codex", args, false)); !refused(line) {
			t.Errorf("%q: gated codex started: %s", args, line)
		}
	}
	s := gated("codex", "", false)
	s.Sandbox, s.SandboxRyshDir, s.Workspace = "strict", "/w/.rysh", "/w"
	if line := nativeAgentCommand(s); !refused(line) {
		t.Errorf("sandboxed gated codex started: %s", line)
	}
}

func TestPlanFirst_CursorAndOpencodeRefused(t *testing.T) {
	for _, kind := range []string{"cursor", "opencode"} {
		if line := nativeAgentCommand(gated(kind, "", false)); !strings.Contains(line, "rysh: plan-first") {
			t.Errorf("%s: gated pane started: %s", kind, line)
		}
	}
}

// The fleet resume (##ansa resume) and the account restart build their own
// line: a gated pane must come back gated there too.
func TestPlanFirst_AnsaResumeKeepsTheGate(t *testing.T) {
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	p := fleetAgentPane(planFirstTestSID, "claude", "")
	p.Meta["agent.args"] = ""
	p.Meta[metaAgentPlanFirst] = "1"
	line, err := ansaResumeLine(p, "claude", planFirstTestSID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line, "--permission-mode plan") || !strings.Contains(line, "--plan-first") {
		t.Fatalf("gated ansa resume: %s", line)
	}
	p.Meta["agent.args"] = "--dangerously-skip-permissions"
	if _, err := ansaResumeLine(p, "claude", planFirstTestSID); err == nil || !strings.Contains(err.Error(), "plan-first") {
		t.Fatalf("gated ansa resume with a bypass flag: %v", err)
	}
	c := fleetAgentPane(planFirstTestSID, "codex", "")
	c.Meta[metaAgentPlanFirst] = "1"
	if _, err := ansaResumeLine(c, "codex", planFirstTestSID); err == nil {
		t.Fatal("gated codex ansa resume with the fleet bypass flag was not refused")
	}
	c.Meta["agent.args"] = ""
	line, err = ansaResumeLine(c, "codex", planFirstTestSID)
	if err != nil || !strings.Contains(line, "-s read-only -a never") {
		t.Fatalf("gated codex ansa resume: %q %v", line, err)
	}
	p.Meta["agent.args"] = ""
	p.Meta[metaAgentPlanApproved] = "2026-11-22T17:30:00Z"
	if line := mustResumeLine(t, p, "claude", planFirstTestSID); strings.Contains(line, "--plan-first") {
		t.Fatalf("approved pane resumed gated: %s", line)
	}
}

func TestPlanFirst_MetaKeysReserved(t *testing.T) {
	for _, k := range []string{metaAgentPlanFirst, metaAgentPlanApproved} {
		if metaKeyReserved(k) == "" {
			t.Errorf("%s is not reserved", k)
		}
	}
}
