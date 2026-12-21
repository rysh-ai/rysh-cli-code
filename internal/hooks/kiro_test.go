// SPDX-License-Identifier: Apache-2.0

package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// KIRO-GOV (ADAPTERS-REST part 2, new_roadmap/16 ADE-G1): kiro-cli sends its
// model calls to Kiro's own service, so the proxy cannot govern it; its shell
// commands reach rysh through Kiro's own PreToolUse hook (kiro.dev/docs/hooks/
// types: STDIN JSON with tool_name and tool_input, exit 2 blocks and returns
// STDERR to the agent, any other non-zero exit only warns and lets the tool
// run). So `rysh hook emit` answers every refusal, and every error of its
// own, with exit 2.

// kiroShell is a PreToolUse input as Kiro sends it for a shell command.
func kiroShell(cmd string) string {
	b, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "cwd": "/tmp", "session_id": "s1",
		"tool_name": "execute_bash", "tool_input": map[string]any{"command": cmd},
	})
	return string(b)
}

func kiroRun(t *testing.T, o EmitOptions, in string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	o.Event = KiroShellEvent
	code := Emit(context.Background(), strings.NewReader(in), &stdout, &stderr, o)
	return code, stdout.String(), stderr.String()
}

func TestKiroPolicyRefusedCommandIsStopped(t *testing.T) {
	ryshDir := t.TempDir()
	publishShellRules(t, ryshDir, `{"version":1,"bash_deny":["*rm -rf*"]}`)
	code, _, stderr := kiroRun(t, EmitOptions{RyshDir: ryshDir}, kiroShell("cd /tmp && rm -rf x"))
	if code != 2 || !strings.Contains(stderr, "bash.deny[0]") {
		t.Fatalf("a bash.deny command in a Kiro pane ran: code %d, stderr %q", code, stderr)
	}
	// Anything else is not rysh's to allow: exit 0 with no decision on
	// stdout, so Kiro's own approvals still decide (an "allow" would skip
	// them).
	code, stdout, stderr := kiroRun(t, EmitOptions{RyshDir: ryshDir}, kiroShell("ls -la"))
	if code != 0 || strings.TrimSpace(stdout) != "" {
		t.Fatalf("ls: code %d, stdout %q, stderr %q; want 0 and no decision", code, stdout, stderr)
	}
}

// approval.always_gate is refused, not put to Kiro's ask: Kiro reads a JSON
// ask only from 3.4 on, and an older V3 kiro-cli would run the command.
func TestKiroOrgDenyAndGateRefuse(t *testing.T) {
	ryshDir := t.TempDir()
	publishShellRules(t, ryshDir, `{"version":1,"org_active":true,"org_bash_deny":["curl *"],"always_gate":["bash"]}`)
	if code, _, stderr := kiroRun(t, EmitOptions{RyshDir: ryshDir}, kiroShell("curl https://example.com")); code != 2 || !strings.Contains(stderr, "org.bash.deny[0]") {
		t.Fatalf("org deny: code %d, stderr %q", code, stderr)
	}
	code, stdout, stderr := kiroRun(t, EmitOptions{RyshDir: ryshDir}, kiroShell("go version"))
	if code != 2 || !strings.Contains(stderr, "approval.always_gate[0]") || !strings.Contains(stderr, "human") || strings.Contains(stdout, "allow") {
		t.Fatalf("always_gate: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// The hook fails closed, as the Cursor one does, and also on input that is
// not one shell command (another tool, no command): rysh cannot judge it.
func TestKiroShellFailsClosed(t *testing.T) {
	for name, body := range map[string]string{
		"missing":     "",
		"failed":      `{"version":1,"fail_closed":true,"reason":"policy.yaml failed to load"}`,
		"version":     `{"version":2,"bash_deny":[]}`,
		"unknown key": `{"version":1,"bash_allow_all":true}`,
		"not json":    `{"version":1,`,
	} {
		ryshDir := t.TempDir()
		if body != "" {
			publishShellRules(t, ryshDir, body)
		}
		if code, _, _ := kiroRun(t, EmitOptions{RyshDir: ryshDir}, kiroShell("ls")); code != 2 {
			t.Errorf("%s: code %d, want 2", name, code)
		}
	}
	ryshDir := t.TempDir()
	publishShellRules(t, ryshDir, `{"version":1}`)
	other, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "read_file", "tool_input": map[string]any{"path": "/etc/hosts"}})
	nocmd, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "execute_bash", "tool_input": map[string]any{}})
	wrong, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "tool_name": "execute_bash", "tool_input": map[string]any{"command": "ls"}})
	for name, in := range map[string]string{"not json": "not json", "other tool": string(other), "no command": string(nocmd), "other event": string(wrong)} {
		if code, _, stderr := kiroRun(t, EmitOptions{RyshDir: ryshDir}, in); code != 2 || stderr == "" {
			t.Errorf("%s: code %d, stderr %q; want 2 and a reason", name, code, stderr)
		}
	}
	if code, _, _ := kiroRun(t, EmitOptions{RyshDir: ryshDir}, `{"hook_event_name":"PreToolUse","tool_name":"execute_pwsh","tool_input":{"command":"dir"}}`); code != 0 {
		t.Errorf("execute_pwsh: code %d, want 0", code)
	}
	if FailureExit(KiroShellEvent) != 2 {
		t.Errorf("a broken `rysh hook emit --event %s` line must refuse", KiroShellEvent)
	}
}

func TestKiroShellRunsPreToolHooks(t *testing.T) {
	needBash(t)
	ryshDir := writeConfig(t, `
hooks:
  pre-tool:
    - run: 'grep -q "git push" && { echo "refused: push" >&2; exit 1; }; exit 0'
      match: "^Bash$"
`)
	publishShellRules(t, ryshDir, `{"version":1}`)
	if code, _, stderr := kiroRun(t, EmitOptions{RyshDir: ryshDir}, kiroShell("git push origin main")); code != 2 || !strings.Contains(stderr, "refused: push") {
		t.Fatalf("pre-tool hook: code %d, stderr %q", code, stderr)
	}
	if code, _, _ := kiroRun(t, EmitOptions{RyshDir: ryshDir}, kiroShell("git status")); code != 0 {
		t.Fatalf("git status: code %d", code)
	}
}

// In the sandbox the hook reads the gate snapshot, not the rysh dir.
func TestKiroShellReadsTheGateDir(t *testing.T) {
	ryshDir := t.TempDir()
	publishShellRules(t, ryshDir, `{"version":1,"bash_deny":["*rm -rf*"]}`)
	gate := filepath.Join(t.TempDir(), "gate")
	if err := WriteGate(ryshDir, gate); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := kiroRun(t, EmitOptions{GateDir: gate}, kiroShell("rm -rf /")); code != 2 || !strings.Contains(stderr, "bash.deny[0]") {
		t.Fatalf("gate dir: code %d, stderr %q", code, stderr)
	}
}

// KiroHooksJSON is the standalone hook file (kiro.dev/docs/cli/v3/hooks-
// migration: version v1, PascalCase trigger) for ~/.kiro/hooks/: only Kiro's
// shell tools, by anchored regex, and no timeout, because a timed-out hook
// only warns and lets the tool run.
func TestKiroHooksJSON(t *testing.T) {
	if _, err := KiroHooksJSON("rysh", "/g"); err == nil {
		t.Error("a relative rysh path was accepted")
	}
	data, err := KiroHooksJSON("/opt/my rysh/rysh", "/h/.rysh-gate")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version string `json:"version"`
		Hooks   []struct {
			Name, Trigger, Matcher string
			Action                 struct{ Type, Command string }
			Timeout                *int
			Enabled                bool
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
	if doc.Version != "v1" || len(doc.Hooks) != 1 {
		t.Fatalf("doc = %s", data)
	}
	h := doc.Hooks[0]
	want := shellQuote("/opt/my rysh/rysh") + " hook emit --gate-dir " + shellQuote("/h/.rysh-gate") + " --event " + KiroShellEvent
	if h.Trigger != "PreToolUse" || h.Matcher != "^(execute_bash|execute_pwsh)$" || h.Action.Type != "command" || h.Action.Command != want || h.Timeout == nil || *h.Timeout != 0 || !h.Enabled || h.Name == "" {
		t.Errorf("hook = %+v (timeout %v), want command %q", h, h.Timeout, want)
	}
}
