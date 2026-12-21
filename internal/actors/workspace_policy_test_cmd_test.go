// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// POLICY-TEST (sprint 0.2.30): ##policy test <file> dry-runs a candidate
// policy against claude's shell calls in this workspace; nothing is switched on.

var ptNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func ptSetup(t *testing.T) (ws string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	ws = filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, c := range []struct {
		ago time.Duration
		cmd string
	}{
		{5 * 24 * time.Hour, "rm -rf old"},
		{time.Hour, "rm -rf build"},
		{time.Hour, "curl -H 'X-Key: s3cr3t-value' https://api rm -rf"},
		{time.Hour, "ls"},
	} {
		b, _ := json.Marshal(map[string]any{"type": "assistant", "timestamp": ptNow.Add(-c.ago).Format(time.RFC3339), "cwd": ws,
			"message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]string{"command": c.cmd}}}}})
		lines = append(lines, string(b))
	}
	tr := filepath.Join(home, "projects", "-repo", "11111111-2222-4333-8444-555555555555.jsonl")
	if err := os.MkdirAll(filepath.Dir(tr), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tr, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "strict.yaml"), []byte("bash:\n  deny: [\"*rm -rf*\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestPolicyTestCommandDryRunsTheCandidate(t *testing.T) {
	ws := ptSetup(t)
	var out strings.Builder
	env := policyTestEnv{Current: policy.Empty(), Workspace: ws, Now: ptNow, Known: []string{"s3cr3t-value"}}
	if err := runPolicyTest(&out, []string{"strict.yaml", "--since", "3d"}, env); err != nil {
		t.Fatalf("##policy test: %v\n%s", err, out.String())
	}
	text := out.String()
	for _, want := range []string{"2 would be stricter", "rm -rf build", "nothing is switched on"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "rm -rf old") {
		t.Errorf("a call older than --since 3d was replayed:\n%s", text)
	}
	if strings.Contains(text, "s3cr3t-value") {
		t.Errorf("a session secret reached the output:\n%s", text)
	}
	// The default window is 7 days.
	out.Reset()
	if err := runPolicyTest(&out, []string{"strict.yaml"}, env); err != nil || !strings.Contains(out.String(), "3 would be stricter") {
		t.Errorf("default window: %v\n%s", err, out.String())
	}
}

func TestPolicyTestCommandRefuses(t *testing.T) {
	ws := ptSetup(t)
	env := policyTestEnv{Current: policy.Empty(), Workspace: ws, Now: ptNow}
	for name, args := range map[string][]string{
		"no file":      nil,
		"missing file": {"nope.yaml"},
		"bad since":    {"strict.yaml", "--since", "lately"},
		"bad max":      {"strict.yaml", "--max", "0"},
	} {
		var out strings.Builder
		if err := runPolicyTest(&out, args, env); err == nil {
			t.Errorf("%s: accepted:\n%s", name, out.String())
		}
	}
	if !strings.Contains(policyUsage, "##policy test <file>") {
		t.Errorf("usage lacks test: %q", policyUsage)
	}
}
