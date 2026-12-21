// SPDX-License-Identifier: Apache-2.0

package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// CURSOR-GOV (new_roadmap/16 ADE-G1): Cursor's agent sends its model calls to
// Cursor, so the proxy cannot govern it; its shell commands reach rysh through
// Cursor's own beforeShellExecution hook, which runs `rysh hook emit`. A
// command the policy refuses is stopped there.

// publishShellRules writes what the daemon publishes for a hook process:
// <rysh>/sandbox/shell-rules.json.
func publishShellRules(t *testing.T, ryshDir, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(ryshDir, "sandbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ryshDir, "sandbox", "shell-rules.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// cursorShell is a beforeShellExecution input as Cursor sends it.
func cursorShell(cmd string) string {
	b, _ := json.Marshal(map[string]any{
		"hook_event_name": "beforeShellExecution", "command": cmd, "cwd": "/tmp", "sandbox": false,
		"conversation_id": "c1", "generation_id": "g1", "cursor_version": "2026.11.19", "workspace_roots": []string{"/tmp"},
	})
	return string(b)
}

// cursorAnswer runs one beforeShellExecution call and decodes Cursor's answer.
func cursorAnswer(t *testing.T, ryshDir, in string) (int, map[string]any, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Emit(context.Background(), strings.NewReader(in), &stdout, &stderr, EmitOptions{RyshDir: ryshDir, Event: "beforeShellExecution"})
	var out map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		// Cursor blocks a permission hook whose stdout is not JSON; every
		// answer, a pass included, must be one JSON object.
		t.Fatalf("stdout is not one JSON object (%v): %q (code %d, stderr %q)", err, stdout.String(), code, stderr.String())
	}
	return code, out, stderr.String()
}

func TestCursorPolicyRefusedCommandIsStopped(t *testing.T) {
	ryshDir := t.TempDir()
	publishShellRules(t, ryshDir, `{"version":1,"bash_deny":["*rm -rf*"]}`)
	code, out, stderr := cursorAnswer(t, ryshDir, cursorShell("cd /tmp && rm -rf x"))
	if code != 2 || out["permission"] != "deny" {
		t.Fatalf("a bash.deny command in a Cursor pane ran: code %d, answer %v, stderr %q", code, out, stderr)
	}
	for _, s := range []any{out["user_message"], out["agent_message"], stderr} {
		if m, _ := s.(string); !strings.Contains(m, "bash.deny[0]") {
			t.Errorf("the refusal does not name the rule: %q", s)
		}
	}

	// Anything else is not rysh's to allow: the answer has no permission, so
	// Cursor's own approvals still decide (an "allow" would skip them).
	code, out, stderr = cursorAnswer(t, ryshDir, cursorShell("ls -la"))
	if code != 0 || len(out) != 0 {
		t.Fatalf("ls: code %d, answer %v, stderr %q; want 0 and {}", code, out, stderr)
	}
}

func TestCursorOrgDenyAndGate(t *testing.T) {
	ryshDir := t.TempDir()
	publishShellRules(t, ryshDir, `{"version":1,"org_active":true,"org_bash_deny":["curl *"],"always_gate":["bash"]}`)
	code, out, _ := cursorAnswer(t, ryshDir, cursorShell("curl https://example.com"))
	if m, _ := out["user_message"].(string); code != 2 || out["permission"] != "deny" || !strings.Contains(m, "org.bash.deny[0]") {
		t.Fatalf("org deny: code %d, answer %v", code, out)
	}
	// approval.always_gate on bash: a human decides, through Cursor's ask.
	code, out, _ = cursorAnswer(t, ryshDir, cursorShell("go version"))
	if m, _ := out["user_message"].(string); code != 0 || out["permission"] != "ask" || !strings.Contains(m, "approval.always_gate[0]") {
		t.Fatalf("always_gate: code %d, answer %v", code, out)
	}
}

// The hook fails closed: no published rules (not started by a running rysh
// session), rules the daemon marked failed, a version or a key it does not
// know, or input it cannot read all stop the command.
func TestCursorShellFailsClosed(t *testing.T) {
	for name, body := range map[string]string{
		"missing":     "",
		"failed":      `{"version":1,"fail_closed":true,"reason":"policy.yaml failed to load"}`,
		"blocked":     `{"version":1,"fail_closed":true,"reason":"required secret(s) not registered for redaction: K"}`,
		"version":     `{"version":2,"bash_deny":[]}`,
		"unknown key": `{"version":1,"bash_allow_all":true}`,
		"not json":    `{"version":1,`,
	} {
		ryshDir := t.TempDir()
		if body != "" {
			publishShellRules(t, ryshDir, body)
		}
		code, out, _ := cursorAnswer(t, ryshDir, cursorShell("ls"))
		if code != 2 || out["permission"] != "deny" {
			t.Errorf("%s: code %d, answer %v; want 2 and deny", name, code, out)
		}
	}
	ryshDir := t.TempDir()
	publishShellRules(t, ryshDir, `{"version":1}`)
	var stdout, stderr bytes.Buffer
	if code := Emit(context.Background(), strings.NewReader("not json"), &stdout, &stderr, EmitOptions{RyshDir: ryshDir, Event: "beforeShellExecution"}); code != 2 {
		t.Errorf("unreadable beforeShellExecution input: code %d, want 2", code)
	}
	if FailureExit("beforeShellExecution") != 2 {
		t.Errorf("a broken `rysh hook emit --event beforeShellExecution` line must refuse")
	}
}

// The workspace's hooks.yaml pre-tool scripts see a Cursor command as a Bash
// call, so a rule written for claude's Bash also stops it.
func TestCursorShellRunsPreToolHooks(t *testing.T) {
	needBash(t)
	ryshDir := writeConfig(t, `
hooks:
  pre-tool:
    - run: 'grep -q "git push" && { echo "refused: push" >&2; exit 1; }; exit 0'
      match: "^Bash$"
`)
	publishShellRules(t, ryshDir, `{"version":1}`)
	code, out, _ := cursorAnswer(t, ryshDir, cursorShell("git push origin main"))
	if m, _ := out["user_message"].(string); code != 2 || out["permission"] != "deny" || !strings.Contains(m, "refused: push") {
		t.Fatalf("pre-tool hook: code %d, answer %v", code, out)
	}
	if code, out, _ := cursorAnswer(t, ryshDir, cursorShell("git status")); code != 0 || len(out) != 0 {
		t.Fatalf("git status: code %d, answer %v", code, out)
	}
}
