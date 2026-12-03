// SPDX-License-Identifier: Apache-2.0

package timeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A synthetic claude project directory, in the layout claude writes:
// <projects>/<project>/<session>.jsonl and, per subagent,
// <projects>/<project>/<session>/subagents/agent-<id>.jsonl + .meta.json.
type fixture struct {
	t       *testing.T
	dir     string // the project directory
	session string
	base    time.Time
	lines   []string
	n       int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "projects", "-tmp-repo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, dir: dir, session: "0f0f0f0f-1111-4222-8333-444444444444",
		base: time.Date(2026, 11, 14, 21, 0, 0, 0, time.UTC)}
}

// line appends one transcript record at base+sec seconds.
func (f *fixture) line(sec int, rec map[string]any) {
	f.n++
	rec["uuid"] = "u-" + itoa(f.n)
	rec["timestamp"] = f.base.Add(time.Duration(sec) * time.Second).Format(time.RFC3339Nano)
	rec["sessionId"] = f.session
	if _, ok := rec["isSidechain"]; !ok {
		rec["isSidechain"] = false
	}
	b, err := json.Marshal(rec)
	if err != nil {
		f.t.Fatal(err)
	}
	f.lines = append(f.lines, string(b))
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func (f *fixture) prompt(sec int, text string) {
	f.line(sec, map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
}

func (f *fixture) assistant(sec int, blocks ...map[string]any) {
	f.line(sec, map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": blocks}})
}

func (f *fixture) result(sec int, callID string, isErr bool, decision map[string]any) {
	rec := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []map[string]any{
		{"type": "tool_result", "tool_use_id": callID, "is_error": isErr, "content": "RESULT BODY NEVER SHOWN"}}}}
	if decision != nil {
		rec["permissionDecision"] = decision
	}
	f.line(sec, rec)
}

func text(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

func toolUse(id, name string, input map[string]any) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}
}

func (f *fixture) path() string { return filepath.Join(f.dir, f.session+".jsonl") }

func (f *fixture) write() string {
	f.t.Helper()
	if err := os.WriteFile(f.path(), []byte(strings.Join(f.lines, "\n")+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return f.path()
}

// subagent writes one subagent transcript started by the parent's tool call.
func (f *fixture) subagent(agentID, callID, agentType, desc string, startSec int, toolName, file string) {
	f.t.Helper()
	dir := filepath.Join(f.dir, f.session, "subagents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	meta, _ := json.Marshal(map[string]any{"agentType": agentType, "description": desc, "toolUseId": callID})
	if err := os.WriteFile(filepath.Join(dir, "agent-"+agentID+".meta.json"), meta, 0o600); err != nil {
		f.t.Fatal(err)
	}
	var lines []string
	add := func(sec int, rec map[string]any) {
		rec["uuid"] = "s-" + agentID + "-" + itoa(len(lines))
		rec["timestamp"] = f.base.Add(time.Duration(sec) * time.Second).Format(time.RFC3339Nano)
		rec["isSidechain"] = true
		rec["agentId"] = agentID
		b, _ := json.Marshal(rec)
		lines = append(lines, string(b))
	}
	add(startSec, map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "SUBAGENT PROMPT"}})
	add(startSec+1, map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []map[string]any{
		toolUse("sub-call-1", toolName, map[string]any{"file_path": file})}}})
	add(startSec+2, map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []map[string]any{
		{"type": "tool_result", "tool_use_id": "sub-call-1", "content": "x"}}}})
	if err := os.WriteFile(filepath.Join(dir, "agent-"+agentID+".jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func kinds(evs []Event) string {
	var s []string
	for _, e := range evs {
		k := e.Kind
		if e.Agent != AgentMain {
			k = e.Agent + "/" + k
		}
		s = append(s, k)
	}
	return strings.Join(s, " ")
}

func find(t *testing.T, evs []Event, ok func(Event) bool) Event {
	t.Helper()
	for _, e := range evs {
		if ok(e) {
			return e
		}
	}
	t.Fatalf("no such event in %s", kinds(evs))
	return Event{}
}

// The main session: prompts, replies and tool calls in order, results linked
// to their calls by call_id, approvals only where a person (or a rejection)
// decided, thinking and bookkeeping records left out.
func TestReadClaudeSessionTurnsToolsApprovals(t *testing.T) {
	f := newFixture(t)
	f.line(0, map[string]any{"type": "permission-mode", "permissionMode": "default"})
	f.prompt(1, "fix the login bug\nplease")
	f.assistant(2, map[string]any{"type": "thinking", "thinking": "SECRET THOUGHTS"})
	f.assistant(3, text("Looking at the handler."))
	f.assistant(4, toolUse("call-bash", "Bash", map[string]any{"command": "go test ./auth/...\necho second line", "description": "run the auth tests"}))
	f.result(5, "call-bash", false, map[string]any{"decision": "accept", "source": "config"})
	f.assistant(6, toolUse("call-edit", "Edit", map[string]any{"file_path": "/tmp/repo/auth/login.go", "old_string": "OLD BODY", "new_string": "NEW BODY"}))
	f.result(7, "call-edit", false, map[string]any{"decision": "accept", "source": "user_temporary"})
	f.assistant(8, toolUse("call-rm", "Bash", map[string]any{"command": "rm -rf /"}))
	f.result(9, "call-rm", true, map[string]any{"decision": "reject", "source": "user_reject"})
	f.assistant(10, toolUse("call-mcp", "mcp__acme__deploy", map[string]any{"token": "MCP INPUT NEVER SHOWN"}))
	f.result(11, "call-mcp", false, nil)
	f.line(12, map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"role": "user", "content": "META NEVER SHOWN"}})
	f.assistant(13, text("Done."))
	f.write()

	evs, err := ReadClaudeSession(f.path(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := "prompt reply tool_call tool_result tool_call approval tool_result tool_call approval tool_result tool_call tool_result reply"
	if got := kinds(evs); got != want {
		t.Fatalf("kinds:\n got %s\nwant %s", got, want)
	}
	for i := 1; i < len(evs); i++ {
		if evs[i].At < evs[i-1].At {
			t.Errorf("events out of order at %d: %d < %d", i, evs[i].At, evs[i-1].At)
		}
	}
	seen := map[string]bool{}
	for _, e := range evs {
		if e.ID == "" || seen[e.ID] {
			t.Errorf("event id %q empty or repeated", e.ID)
		}
		seen[e.ID] = true
		if e.Source != SourceClaude || e.Agent != AgentMain {
			t.Errorf("event %s: source %q agent %q", e.ID, e.Source, e.Agent)
		}
		for _, never := range []string{"SECRET THOUGHTS", "RESULT BODY", "OLD BODY", "NEW BODY", "MCP INPUT", "META NEVER", "second line"} {
			if strings.Contains(e.Summary, never) {
				t.Errorf("event %s summary leaks %q: %q", e.ID, never, e.Summary)
			}
		}
	}
	p := evs[0]
	if p.Summary != "fix the login bug please" || p.At != f.base.Add(time.Second).UnixMilli() {
		t.Errorf("prompt = %+v", p)
	}
	bash := find(t, evs, func(e Event) bool { return e.Kind == KindToolCall && e.CallID == "call-bash" })
	if bash.Tool != "Bash" || bash.Summary != "go test ./auth/..." {
		t.Errorf("bash call = %+v", bash)
	}
	edit := find(t, evs, func(e Event) bool { return e.Kind == KindToolCall && e.CallID == "call-edit" })
	if edit.Summary != "/tmp/repo/auth/login.go" {
		t.Errorf("edit call summary = %q", edit.Summary)
	}
	mcp := find(t, evs, func(e Event) bool { return e.Kind == KindToolCall && e.CallID == "call-mcp" })
	if mcp.Summary != "" || mcp.Tool != "mcp__acme__deploy" {
		t.Errorf("an unknown tool's input must not be summarised: %+v", mcp)
	}
	acc := find(t, evs, func(e Event) bool { return e.Kind == KindApproval && e.CallID == "call-edit" })
	if acc.Decision != "accept" || acc.By != "user" || acc.Tool != "Edit" {
		t.Errorf("user approval = %+v", acc)
	}
	rej := find(t, evs, func(e Event) bool { return e.Kind == KindApproval && e.CallID == "call-rm" })
	if rej.Decision != "reject" || rej.By != "user" {
		t.Errorf("user rejection = %+v", rej)
	}
	res := find(t, evs, func(e Event) bool { return e.Kind == KindToolResult && e.CallID == "call-rm" })
	if !res.Error || res.Tool != "Bash" {
		t.Errorf("failed result = %+v", res)
	}
	for _, e := range evs {
		if e.Kind == KindApproval && e.CallID == "call-bash" {
			t.Errorf("a config-allowed call is listed as an approval: %+v", e)
		}
	}
}

// A subagent's own calls come from its transcript file, tagged with its id,
// and its start is linked to the parent's Agent call.
func TestReadClaudeSessionSubagents(t *testing.T) {
	f := newFixture(t)
	f.prompt(1, "review the module")
	f.assistant(2, toolUse("call-agent", "Agent", map[string]any{"subagent_type": "Explore", "description": "find the auth code", "prompt": "LONG PROMPT NEVER SHOWN"}))
	f.result(9, "call-agent", false, nil)
	f.assistant(10, text("It is in auth/."))
	f.write()
	f.subagent("a1b2c3", "call-agent", "Explore", "find the auth code", 3, "Read", "/tmp/repo/auth/login.go")

	evs, err := ReadClaudeSession(f.path(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := "prompt tool_call a1b2c3/subagent_start a1b2c3/prompt a1b2c3/tool_call a1b2c3/tool_result tool_result reply"
	if got := kinds(evs); got != want {
		t.Fatalf("kinds:\n got %s\nwant %s", got, want)
	}
	call := find(t, evs, func(e Event) bool { return e.Kind == KindToolCall && e.CallID == "call-agent" })
	if call.Summary != "Explore: find the auth code" {
		t.Errorf("agent call summary = %q", call.Summary)
	}
	start := find(t, evs, func(e Event) bool { return e.Kind == KindSubagentStart })
	if start.CallID != "call-agent" || start.Summary != "Explore: find the auth code" || start.Agent != "a1b2c3" {
		t.Errorf("subagent start = %+v", start)
	}
	sub := find(t, evs, func(e Event) bool { return e.Agent == "a1b2c3" && e.Kind == KindToolCall })
	if sub.Tool != "Read" || sub.Summary != "/tmp/repo/auth/login.go" {
		t.Errorf("subagent call = %+v", sub)
	}
	if p := find(t, evs, func(e Event) bool { return e.Agent == "a1b2c3" && e.Kind == KindPrompt }); strings.Contains(p.Summary, "SUBAGENT PROMPT") == false {
		t.Errorf("subagent prompt = %+v", p)
	}
}

// Large transcripts are read from their tail only; a torn first line is
// skipped, never an error. A torn last line (claude mid-write) is skipped too.
func TestReadClaudeSessionTailAndTornLines(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 200; i++ {
		f.prompt(i, "prompt number "+itoa(i)+" "+strings.Repeat("x", 200))
	}
	path := f.write()
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fh.WriteString(`{"type":"user","message":{"content":"half`)
	fh.Close()

	evs, err := ReadClaudeSession(path, Options{MaxBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) == 0 || len(evs) > 20 {
		t.Fatalf("tail read gave %d events", len(evs))
	}
	if last := evs[len(evs)-1]; !strings.HasPrefix(last.Summary, "prompt number 199 ") {
		t.Errorf("the tail does not end at the newest record: %q", last.Summary)
	}
	if evs, err = ReadClaudeSession(path, Options{}); err != nil || len(evs) != 200 {
		t.Errorf("full read: %d events, %v", len(evs), err)
	}
}

// Summaries are one bounded line with no control characters.
func TestSummaryIsBoundedAndClean(t *testing.T) {
	f := newFixture(t)
	f.prompt(1, "a\x1b[31mred\x07\tb\r\n"+strings.Repeat("é", 1000))
	f.write()
	evs, err := ReadClaudeSession(f.path(), Options{})
	if err != nil || len(evs) != 1 {
		t.Fatalf("%v %v", evs, err)
	}
	s := evs[0].Summary
	if len([]rune(s)) > MaxSummary+1 || strings.ContainsAny(s, "\x1b\x07\r\n\t") {
		t.Errorf("summary not bounded or not clean: %q", s)
	}
	if !strings.HasPrefix(s, "a�[31mred� b ") {
		t.Errorf("summary = %q", s[:30])
	}
}

// Window keeps events at or after since (unix ms, inclusive: clients dedup by
// id) and the newest limit of them.
func TestWindow(t *testing.T) {
	var evs []Event
	for i := 0; i < 10; i++ {
		evs = append(evs, Event{ID: itoa(i), At: int64(1000 + i)})
	}
	got, next := Window(evs, 1005, 3)
	if len(got) != 3 || got[0].ID != "7" || got[2].ID != "9" || next != 1009 {
		t.Errorf("window = %v next %d", got, next)
	}
	got, next = Window(evs, 0, 0)
	if len(got) != 10 || next != 1009 {
		t.Errorf("unbounded window = %d next %d", len(got), next)
	}
	if got, next = Window(nil, 5, 3); len(got) != 0 || next != 5 {
		t.Errorf("empty window = %v next %d", got, next)
	}
}
