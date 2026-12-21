// SPDX-License-Identifier: Apache-2.0

package policytest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

var now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// line is one claude transcript entry: an assistant turn with one tool call.
func line(t *testing.T, at time.Time, cwd, tool string, input map[string]string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "assistant", "timestamp": at.Format(time.RFC3339Nano), "cwd": cwd, "sessionId": "s",
		"message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "running it"},
			map[string]any{"type": "tool_use", "id": "t1", "name": tool, "input": input},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeTranscript(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadClaudeKeepsCallsInTheWindowAndTheWorkspace(t *testing.T) {
	projects := t.TempDir()
	ws := filepath.Join(t.TempDir(), "repo")
	writeTranscript(t, filepath.Join(projects, "-w-repo", "11111111-2222-4333-8444-555555555555.jsonl"),
		line(t, now.Add(-10*24*time.Hour), ws, "Bash", map[string]string{"command": "too old"}),
		line(t, now.Add(-2*24*time.Hour), ws, "Bash", map[string]string{"command": "rm -rf build"}),
		line(t, now.Add(-2*24*time.Hour+time.Minute), filepath.Join(ws, "sub"), "Read", map[string]string{"file_path": "a.go"}),
		line(t, now.Add(-24*time.Hour), filepath.Join(ws+"-other"), "Bash", map[string]string{"command": "another repo"}),
		`{"type":"user","timestamp":"2026-12-06T10:00:00Z","cwd":"`+ws+`","message":{"role":"user","content":"hi"}}`,
		`not json at all`,
	)
	// A subagent's transcript is read too.
	writeTranscript(t, filepath.Join(projects, "-w-repo", "11111111-2222-4333-8444-555555555555", "subagents", "agent-1.jsonl"),
		line(t, now.Add(-time.Hour), ws, "Bash", map[string]string{"command": "go test ./..."}))

	calls, err := ReadClaude(projects, ws, now.Add(-7*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range calls {
		got = append(got, c.Tool+"|"+c.Command)
		if c.Agent != "claude" || c.At.IsZero() {
			t.Errorf("call %+v: want agent claude and a time", c)
		}
	}
	want := []string{"Bash|rm -rf build", "Read|", "Bash|go test ./..."}
	if strings.Join(got, ";") != strings.Join(want, ";") {
		t.Fatalf("calls %q, want %q (in the window, in the workspace, oldest first)", got, want)
	}
}

func TestReadClaudeWithNoTranscriptsIsEmpty(t *testing.T) {
	calls, err := ReadClaude(filepath.Join(t.TempDir(), "none"), "/w", now)
	if err != nil || len(calls) != 0 {
		t.Fatalf("calls %v err %v, want none and no error", calls, err)
	}
}

func writePolicy(t *testing.T, doc string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "candidate.yaml")
	if err := os.WriteFile(p, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustLoad(t *testing.T, doc string) *policy.Policy {
	t.Helper()
	p, err := LoadCandidate(writePolicy(t, doc))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadCandidateRefusesAMissingOrBrokenFile(t *testing.T) {
	if _, err := LoadCandidate(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Error("a missing candidate was loaded")
	}
	if _, err := LoadCandidate(writePolicy(t, "bash: [not: a: map\n")); err == nil {
		t.Error("an unparseable candidate was loaded")
	}
	if _, err := LoadCandidate(writePolicy(t, "bash:\n  deny: [\"*rm -rf*\"]\n")); err != nil {
		t.Errorf("a good candidate: %v", err)
	}
}

func shell(cmd string) Call {
	return Call{At: now, Agent: "claude", Tool: "Bash", Command: cmd}
}

func TestReplaySortsEveryChangedVerdict(t *testing.T) {
	current := mustLoad(t, "bash:\n  deny: [\"*curl*\"]\n")
	candidate := mustLoad(t, "bash:\n  deny: [\"*rm -rf*\"]\napproval:\n  always_gate: [\"bash\"]\n")
	calls := []Call{
		shell("cd /t && rm -rf build"), // allow -> deny
		shell("curl https://x"),        // deny  -> ask (always_gate)
		shell("ls"),                    // allow -> ask
		{At: now, Agent: "claude", Tool: "Read"},
	}
	r := Replay(current, candidate, calls)
	if r.Calls != 3 || r.NotReplayed != 1 {
		t.Fatalf("calls %d not replayed %d, want 3 and 1", r.Calls, r.NotReplayed)
	}
	if len(r.Tighter) != 2 || len(r.Looser) != 1 || r.Same != 0 {
		t.Fatalf("tighter %d looser %d same %d, want 2 1 0: %+v", len(r.Tighter), len(r.Looser), r.Same, r)
	}
	if row := r.Tighter[0]; row.Command != "cd /t && rm -rf build" || row.Now != Allow || row.Then != Deny || row.Rule != "bash.deny[0]" {
		t.Errorf("tighter[0] %+v, want allow -> deny by bash.deny[0]", row)
	}
	if row := r.Looser[0]; row.Command != "curl https://x" || row.Now != Deny || row.Then != Ask {
		t.Errorf("looser[0] %+v, want deny -> ask", row)
	}
	if same := Replay(current, current, calls); same.Same != 3 || len(same.Tighter)+len(same.Looser) != 0 {
		t.Errorf("the policy in force against itself: %+v, want 3 same", same)
	}
}

func TestFormatRedactsAndCaps(t *testing.T) {
	r := Report{Calls: 3, Same: 0, Tighter: []Row{
		{Call: shell("curl -H 'Authorization: s3cr3t' x"), Now: Allow, Then: Deny, Rule: "bash.deny[0]"},
		{Call: shell("rm -rf a"), Now: Allow, Then: Deny, Rule: "bash.deny[1]"},
	}}
	var b bytes.Buffer
	r.Format(&b, func(s string) string { return strings.ReplaceAll(s, "s3cr3t", "[secret]") }, 1)
	out := b.String()
	if strings.Contains(out, "s3cr3t") {
		t.Fatalf("a secret reached the output:\n%s", out)
	}
	for _, want := range []string{"3 shell", "2 would be stricter", "[secret]", "bash.deny[0]", "allow -> deny", "1 more"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "rm -rf a") {
		t.Errorf("max 1 printed a second row:\n%s", out)
	}
}

func TestRunMergesTheOrgPolicyOverTheCandidate(t *testing.T) {
	projects := t.TempDir()
	ws := filepath.Join(t.TempDir(), "repo")
	writeTranscript(t, filepath.Join(projects, "-w-repo", "11111111-2222-4333-8444-555555555555.jsonl"),
		line(t, now.Add(-time.Hour), ws, "Bash", map[string]string{"command": "git push --force"}),
		line(t, now.Add(-time.Hour), ws, "Bash", map[string]string{"command": "rm -rf build"}))
	org, err := LoadCandidate(writePolicy(t, "bash:\n  deny: [\"*--force*\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	current := policy.Merge(org, policy.Empty())
	var b bytes.Buffer
	err = Run(&b, Options{Current: current, Org: org, CandidatePath: writePolicy(t, "bash:\n  deny: [\"*rm -rf*\"]\n"),
		ProjectsDir: projects, Workspace: ws, Since: now.Add(-7 * 24 * time.Hour), Redact: func(s string) string { return s }, Max: 10})
	if err != nil {
		t.Fatalf("run: %v\n%s", err, b.String())
	}
	out := b.String()
	// The org deny still holds under the candidate: only rm -rf changes.
	if !strings.Contains(out, "1 would be stricter") || !strings.Contains(out, "rm -rf build") || strings.Contains(out, "git push --force") {
		t.Errorf("want only rm -rf as stricter (the org deny on --force holds either way):\n%s", out)
	}
	if err := Run(&b, Options{CandidatePath: filepath.Join(t.TempDir(), "nope.yaml"), ProjectsDir: projects, Workspace: ws}); err == nil {
		t.Error("a missing candidate ran")
	}
}
