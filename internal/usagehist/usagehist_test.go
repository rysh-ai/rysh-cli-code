// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// now is the fixed clock of every test: 2026-11-22 12:00 UTC.
var now = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

func writeFile(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// claudeReply is one transcript line of an assistant reply, the shape Claude
// Code writes: one line per content block, the same message id and request id
// on each, usage repeated.
func claudeReply(ts, id, req, model, cwd string, in, out, cr, cw int, text string) string {
	b, _ := json.Marshal(map[string]any{
		"type": "assistant", "timestamp": ts, "requestId": req, "cwd": cwd, "sessionId": "s1",
		"message": map[string]any{
			"id": id, "model": model, "role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": text}},
			"usage": map[string]any{"input_tokens": in, "output_tokens": out,
				"cache_read_input_tokens": cr, "cache_creation_input_tokens": cw},
		},
	})
	return string(b)
}

func userLine(ts, text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "timestamp": ts,
		"message": map[string]any{"role": "user", "content": text}})
	return string(b)
}

func opts(t *testing.T, claude, codex string, days int) Options {
	return Options{ClaudeDir: claude, CodexDir: codex, Days: days, Now: now,
		WorkspaceOf: func(cwd string) string { return cwd }}
}

func only(t *testing.T, s Scan) Row {
	t.Helper()
	if len(s.Rows) != 1 {
		t.Fatalf("want 1 row, got %d: %+v", len(s.Rows), s.Rows)
	}
	return s.Rows[0]
}

func TestAClaudeReplyCountsOnceWhateverItsContentBlocks(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"),
		userLine("2026-11-21T10:00:00Z", "hello"),
		claudeReply("2026-11-21T10:00:01Z", "msg_1", "req_1", "claude-opus-5-5", "/w/a", 3, 10, 100, 20, "thinking"),
		claudeReply("2026-11-21T10:00:02Z", "msg_1", "req_1", "claude-opus-5-5", "/w/a", 3, 50, 100, 20, "text"),
		claudeReply("2026-11-21T10:00:02Z", "msg_1", "req_1", "claude-opus-5-5", "/w/a", 3, 50, 100, 20, "tool_use"),
		claudeReply("2026-11-21T10:01:00Z", "msg_2", "req_2", "claude-opus-5-5", "/w/a", 1, 7, 5, 0, "done"),
	)
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	r := only(t, s)
	if r.Replies != 2 || r.In != 4 || r.Out != 57 || r.CacheRead != 105 || r.CacheWrite != 20 {
		t.Fatalf("row = %+v, want 2 replies, in 4, out 57 (largest per reply), cache read 105, cache write 20", r)
	}
	if r.Day != "2026-11-21" || r.Harness != HarnessClaude || r.Model != "claude-opus-5-5" || r.Workspace != "/w/a" {
		t.Fatalf("row keys = %+v", r)
	}
}

func TestSubagentTranscriptsAreCounted(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"),
		claudeReply("2026-11-21T10:00:01Z", "msg_1", "req_1", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "x"))
	writeFile(t, filepath.Join(dir, "-proj", "s1", "subagents", "agent-1.jsonl"),
		claudeReply("2026-11-21T10:00:05Z", "msg_9", "req_9", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "y"))
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	if r := only(t, s); r.Replies != 2 {
		t.Fatalf("replies = %d, want 2 (the subagent's reply too)", r.Replies)
	}
}

// A reply copied into a second transcript (a resumed session) counts once.
func TestTheSameReplyInTwoFilesCountsOnce(t *testing.T) {
	dir := t.TempDir()
	line := claudeReply("2026-11-21T10:00:01Z", "msg_1", "req_1", "claude-opus-5-5", "/w/a", 1, 4, 0, 0, "x")
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"), line)
	writeFile(t, filepath.Join(dir, "-proj", "s2.jsonl"), line)
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	if r := only(t, s); r.Replies != 1 || r.Out != 4 {
		t.Fatalf("row = %+v, want the reply once", r)
	}
}

func TestMessageTextNeverReachesTheScan(t *testing.T) {
	const secret = "PLANTED-message-text-value"
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"),
		userLine("2026-11-21T10:00:00Z", "my key is "+secret),
		claudeReply("2026-11-21T10:00:01Z", "msg_1", "req_1", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "echo "+secret),
		"{not json "+secret,
	)
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(s)
	if strings.Contains(string(b), "PLANTED") {
		t.Fatalf("the scan carries message text: %s", b)
	}
}

func TestAnUnreadableLineIsCountedNotGuessed(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"),
		`{"type":"assistant","timestamp":"2026-11-21T10:00:00Z","message":{"id":"m","usage":{"input_tokens":`,
		claudeReply("2026-11-21T10:00:01Z", "msg_1", "req_1", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "x"),
	)
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	if s.Unreadable != 1 {
		t.Fatalf("unreadable = %d, want 1", s.Unreadable)
	}
	if r := only(t, s); r.Replies != 1 {
		t.Fatalf("replies = %d, want only the good one", r.Replies)
	}
}

// Days are UTC days: --days 7 at 2026-11-22 12:00Z is 11-16 .. 11-22.
func TestTheWindowIsWholeUTCDays(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"),
		claudeReply("2026-11-15T23:59:59Z", "msg_old", "r0", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "x"),
		claudeReply("2026-11-16T00:00:00Z", "msg_in", "r1", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "x"),
		claudeReply("2026-11-22T11:00:00Z", "msg_today", "r2", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "x"),
	)
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	days := map[string]bool{}
	for _, r := range s.Rows {
		days[r.Day] = true
	}
	if len(days) != 2 || !days["2026-11-16"] || !days["2026-11-22"] {
		t.Fatalf("days = %v, want 2026-11-16 and 2026-11-22 only", days)
	}
}

// Claude Code writes "<synthetic>" replies for its own local messages; they
// used no model.
func TestSyntheticRepliesAreNotUsage(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"),
		claudeReply("2026-11-21T10:00:01Z", "msg_1", "req_1", "<synthetic>", "/w/a", 0, 0, 0, 0, "x"))
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 0 {
		t.Fatalf("rows = %+v, want none", s.Rows)
	}
}

func codexLine(ts, typ string, payload map[string]any) string {
	b, _ := json.Marshal(map[string]any{"timestamp": ts, "type": typ, "payload": payload})
	return string(b)
}

func codexTokens(ts string, totalIn, totalCached, totalOut, lastIn, lastCached, lastOut int) string {
	return codexLine(ts, "event_msg", map[string]any{"type": "token_count", "info": map[string]any{
		"total_token_usage": map[string]any{"input_tokens": totalIn, "cached_input_tokens": totalCached, "output_tokens": totalOut},
		"last_token_usage":  map[string]any{"input_tokens": lastIn, "cached_input_tokens": lastCached, "output_tokens": lastOut},
	}})
}

// Codex (documented rollout shape; no real Codex records on the build Mac):
// the delta of total_token_usage per event, so a repeated event adds nothing.
// input_tokens includes the cached part, so uncached in = input - cached.
func TestCodexRolloutTokenCounts(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "2026", "11", "21", "rollout-2026-11-21T10-00-00-abc.jsonl"),
		codexLine("2026-11-21T10:00:00Z", "session_meta", map[string]any{"id": "abc", "cwd": "/w/b"}),
		codexLine("2026-11-21T10:00:00Z", "turn_context", map[string]any{"model": "gpt-5.1-codex", "cwd": "/w/b"}),
		codexLine("2026-11-21T10:00:01Z", "response_item", map[string]any{"type": "message", "content": "PLANTED text"}),
		codexTokens("2026-11-21T10:00:02Z", 1000, 400, 50, 1000, 400, 50),
		codexTokens("2026-11-21T10:00:02Z", 1000, 400, 50, 1000, 400, 50), // repeated event
		codexTokens("2026-11-21T10:05:00Z", 3000, 1400, 80, 2000, 1000, 30),
	)
	s, err := Read(opts(t, "", dir, 7))
	if err != nil {
		t.Fatal(err)
	}
	r := only(t, s)
	if r.Harness != HarnessCodex || r.Model != "gpt-5.1-codex" || r.Workspace != "/w/b" || r.Day != "2026-11-21" {
		t.Fatalf("row keys = %+v", r)
	}
	if r.In != 1600 || r.CacheRead != 1400 || r.Out != 80 || r.Replies != 2 {
		t.Fatalf("row = %+v, want in 1600 (3000-1400), cache read 1400, out 80, 2 replies", r)
	}
	if b, _ := json.Marshal(s); strings.Contains(string(b), "PLANTED") {
		t.Fatalf("the scan carries Codex message text: %s", b)
	}
}

func TestRowsAreGroupedByDayHarnessModelAndWorkspace(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"),
		claudeReply("2026-11-21T10:00:01Z", "m1", "r1", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "x"),
		claudeReply("2026-11-21T10:00:02Z", "m2", "r2", "claude-sonnet-5-5", "/w/a", 1, 1, 0, 0, "x"),
		claudeReply("2026-11-21T10:00:03Z", "m3", "r3", "claude-opus-5-5", "/w/b", 1, 1, 0, 0, "x"),
		claudeReply("2026-11-20T10:00:03Z", "m4", "r4", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "x"),
		claudeReply("2026-11-21T11:00:01Z", "m5", "r5", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "x"),
	)
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 4 {
		t.Fatalf("rows = %d, want 4: %+v", len(s.Rows), s.Rows)
	}
	for i := 1; i < len(s.Rows); i++ {
		a, b := s.Rows[i-1], s.Rows[i]
		if a.Day > b.Day || (a.Day == b.Day && a.key() > b.key()) {
			t.Fatalf("rows not sorted by day then key: %+v", s.Rows)
		}
	}
}

func TestWorkspaceIsTheRyshRootElseTheGitTopElseTheCwd(t *testing.T) {
	root := t.TempDir()
	rysh := filepath.Join(root, "ws")
	if err := os.MkdirAll(filepath.Join(rysh, ".rysh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rysh, "sub", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(root, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	ws := NewWorkspaceResolver()
	for _, c := range []struct{ cwd, want string }{
		{filepath.Join(rysh, "sub", "deep"), rysh},
		{filepath.Join(repo, "pkg"), repo},
		{plain, plain},
		{"", ""},
	} {
		if got := ws(c.cwd); got != c.want {
			t.Errorf("workspace(%q) = %q, want %q", c.cwd, got, c.want)
		}
	}
}

func TestCostIsTheListPriceOrMarkedUnknown(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"),
		claudeReply("2026-11-21T10:00:01Z", "m1", "r1", "claude-opus-4-8", "/w/a", 1000, 100, 0, 0, "x"),
		claudeReply("2026-11-21T10:00:02Z", "m2", "r2", "some-unlisted-model", "/w/a", 1000, 100, 0, 0, "x"),
	)
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range s.Rows {
		switch r.Model {
		case "claude-opus-4-8":
			if !r.CostKnown || r.CostMicroUSD != 22500 {
				t.Errorf("opus row = %+v, want known 22500 µUSD (pricing_test)", r)
			}
		case "some-unlisted-model":
			if r.CostKnown || r.CostMicroUSD != 0 {
				t.Errorf("unlisted row = %+v, want unknown and 0", r)
			}
		}
	}
}

// UH-2 (security-lead ledger 493): a model name is untrusted text; anything
// outside the safe set reads as "other".
func TestAModelNameOutsideTheSafeSetIsOther(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"),
		claudeReply("2026-11-21T10:00:01Z", "m1", "r1", "=HYPERLINK(\"x\")", "/w/a", 1, 1, 0, 0, "x"),
		claudeReply("2026-11-21T10:00:02Z", "m2", "r2", strings.Repeat("a", 65), "/w/a", 1, 1, 0, 0, "x"),
		claudeReply("2026-11-21T10:00:03Z", "m3", "r3", "us.anthropic.claude-opus-5-5:0@v1/x", "/w/a", 1, 1, 0, 0, "x"),
	)
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, r := range s.Rows {
		got[r.Model] += r.Replies
	}
	if got["other"] != 2 || got["us.anthropic.claude-opus-5-5:0@v1/x"] != 1 || len(got) != 2 {
		t.Fatalf("models = %v, want other x2 and the safe name x1", got)
	}
}

// UH-4: regular files only, never through a symlink (file or directory).
func TestSymlinksAreNotFollowed(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "x.jsonl"),
		claudeReply("2026-11-21T10:00:01Z", "m1", "r1", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "x"))
	writeFile(t, filepath.Join(outside, "d", "y.jsonl"),
		claudeReply("2026-11-21T10:00:02Z", "m2", "r2", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "x"))
	if err := os.MkdirAll(filepath.Join(dir, "-proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "x.jsonl"), filepath.Join(dir, "-proj", "s1.jsonl")); err != nil {
		t.Skip("no symlinks here")
	}
	if err := os.Symlink(filepath.Join(outside, "d"), filepath.Join(dir, "-linked")); err != nil {
		t.Fatal(err)
	}
	s, err := Read(opts(t, dir, "", 7))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 0 {
		t.Fatalf("rows = %+v, want none: both came through a symlink", s.Rows)
	}
}

// UH-4: a line over the cap is skipped and counted; a file over the cap is
// skipped and named, never read in part.
func TestTheLineAndFileCapsSkipAndSaySo(t *testing.T) {
	dir := t.TempDir()
	big := claudeReply("2026-11-21T10:00:01Z", "m1", "r1", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, strings.Repeat("z", 2000))
	writeFile(t, filepath.Join(dir, "-proj", "s1.jsonl"),
		big,
		claudeReply("2026-11-21T10:00:02Z", "m2", "r2", "claude-opus-5-5", "/w/a", 1, 1, 0, 0, "x"))
	writeFile(t, filepath.Join(dir, "-proj", "s2.jsonl"), big, big, big)
	o := opts(t, dir, "", 7)
	o.MaxLine = 1024
	o.MaxFile = 4096
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if s.LongLines != 1 {
		t.Errorf("long lines = %d, want 1", s.LongLines)
	}
	if len(s.SkippedFiles) != 1 || filepath.Base(s.SkippedFiles[0]) != "s2.jsonl" {
		t.Errorf("skipped files = %v, want s2.jsonl", s.SkippedFiles)
	}
	if r := only(t, s); r.Replies != 1 {
		t.Errorf("replies = %d, want only the short line of s1", r.Replies)
	}
}
