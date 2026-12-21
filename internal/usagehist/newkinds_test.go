// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// T3-6b: Pi, Grok Build and Muse Code keep their own usage records; each is
// read on this machine like Claude Code and Codex. Formats: Pi
// docs/session-format.md + message-types.md (earendil-works/pi 1f4c30ba);
// Grok and Muse as T3 Code reads them (pingdotgg/t3code df49b4e9, format
// facts only).

func jsonLine(v any) string { b, _ := json.Marshal(v); return string(b) }

func piSession(cwd string) string {
	return jsonLine(map[string]any{"type": "session", "version": 3, "id": "s1", "timestamp": "2026-11-22T09:00:00.000Z", "cwd": cwd})
}

func piReply(ts, id, model string, in, out, cr, cw int, cost float64, text string) string {
	return jsonLine(map[string]any{"type": "message", "id": id, "parentId": "p", "timestamp": ts,
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}},
			"api": "anthropic-messages", "provider": "anthropic", "model": model,
			"usage": map[string]any{"input": in, "output": out, "cacheRead": cr, "cacheWrite": cw, "reasoning": 1,
				"totalTokens": in + out + cr + cw, "cost": map[string]any{"total": cost}}}})
}

func piOpts(t *testing.T, dir string) Options {
	o := opts(t, "", "", 7)
	o.PiDir = dir
	return o
}

func TestPiAssistantRepliesAreRead(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "--w--", "2026-11-22T09-00-00_s1.jsonl"),
		piSession("/w"),
		jsonLine(map[string]any{"type": "message", "id": "u1", "timestamp": "2026-11-22T09:00:01.000Z",
			"message": map[string]any{"role": "user", "content": "x"}}),
		piReply("2026-11-22T09:00:02.000Z", "a1", "claude-sonnet-4-5", 12, 340, 2000, 500, 0.01, "SECRET-PI-TEXT"),
		piReply("2026-11-22T09:00:03.000Z", "a2", "claude-sonnet-4-5", 8, 60, 100, 0, 0, "x"))
	s, err := Read(piOpts(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	r := only(t, s)
	if r.Harness != HarnessPi || r.Model != "claude-sonnet-4-5" || r.Workspace != "/w" || r.Day != "2026-11-22" {
		t.Fatalf("row = %+v", r)
	}
	// Pi's input is already uncached; reasoning is inside output.
	if r.In != 20 || r.Out != 400 || r.CacheRead != 2100 || r.CacheWrite != 500 || r.Replies != 2 {
		t.Fatalf("tokens = %+v", r)
	}
	if strings.Contains(jsonLine(s), "SECRET-PI-TEXT") {
		t.Fatal("message text reached the scan")
	}
	if strings.Join(s.Harnesses, ",") != "pi" {
		t.Fatalf("harnesses = %v, want pi", s.Harnesses)
	}
}

// A fork copies its entries with the same ids and timestamps: one reply.
func TestPiForkedReplyCountsOnce(t *testing.T) {
	dir := t.TempDir()
	line := piReply("2026-11-22T09:00:02.000Z", "a1", "claude-sonnet-4-5", 10, 10, 0, 0, 0, "x")
	writeFile(t, filepath.Join(dir, "--w--", "a.jsonl"), piSession("/w"), line)
	writeFile(t, filepath.Join(dir, "--w--", "b.jsonl"), piSession("/w"), line)
	s, err := Read(piOpts(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if r := only(t, s); r.Replies != 1 || r.In != 10 {
		t.Fatalf("row = %+v, want one reply", r)
	}
}

// Usage entries, tool results with nested model work, and compactions carry
// usage too; a record with no tokens and no cost is not a reply.
func TestPiOtherUsageRecordsCount(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "--w--", "a.jsonl"),
		piSession("/w"),
		jsonLine(map[string]any{"type": "usage", "id": "u1", "timestamp": "2026-11-22T09:00:02.000Z", "kind": "cache_warm",
			"provider": "anthropic", "model": "claude-sonnet-4-5", "usage": map[string]any{"input": 1, "output": 0, "cacheRead": 0, "cacheWrite": 50}}),
		jsonLine(map[string]any{"type": "message", "id": "t1", "timestamp": "2026-11-22T09:00:03.000Z",
			"message": map[string]any{"role": "toolResult", "content": "x", "usage": map[string]any{"input": 3, "output": 4}}}),
		jsonLine(map[string]any{"type": "compaction", "id": "c1", "timestamp": "2026-11-22T09:00:04.000Z", "summary": "x",
			"usage": map[string]any{"input": 5, "output": 6}}),
		jsonLine(map[string]any{"type": "branch_summary", "id": "b1", "timestamp": "2026-11-22T09:00:05.000Z", "summary": "x",
			"usage": map[string]any{"input": 0, "output": 0}}))
	s, err := Read(piOpts(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	var in, out, cw, n int64
	for _, r := range s.Rows {
		in, out, cw, n = in+r.In, out+r.Out, cw+r.CacheWrite, n+r.Replies
	}
	if in != 9 || out != 10 || cw != 50 || n != 3 {
		t.Fatalf("in %d out %d cw %d replies %d, want 9 10 50 3: %+v", in, out, cw, n, s.Rows)
	}
}

// A model rysh has no list price for keeps the cost Pi reported.
func TestPiUnpricedModelKeepsTheReportedCost(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "--w--", "a.jsonl"), piSession("/w"),
		piReply("2026-11-22T09:00:02.000Z", "a1", "zz-unknown-model", 10, 10, 0, 0, 0.25, "x"))
	s, err := Read(piOpts(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if r := only(t, s); !r.CostKnown || r.CostMicroUSD != 250_000 {
		t.Fatalf("row = %+v, want the reported $0.25", r)
	}
}

func grokTurn(tsSec int64, session, prompt string, usage map[string]any) string {
	return jsonLine(map[string]any{"timestamp": tsSec, "method": "_x.ai/session/update",
		"params": map[string]any{"sessionId": session,
			"update": map[string]any{"sessionUpdate": "turn_completed", "prompt_id": prompt, "stop_reason": "end_turn", "usage": usage},
			"_meta":  map[string]any{"eventId": "e", "agentTimestampMs": tsSec*1000 + 485}}})
}

func grokFields(in, out, cr, cw, ticks int64) map[string]any {
	return map[string]any{"inputTokens": in, "outputTokens": out, "totalTokens": in + out, "cachedReadTokens": cr,
		"cacheCreationTokens": cw, "reasoningTokens": 5, "costUsdTicks": ticks}
}

// grokTS is 2026-11-22T10:00:00Z in seconds.
const grokTS = 1795341600

func TestGrokCompletedTurnsAreReadPerModel(t *testing.T) {
	dir := t.TempDir()
	u := grokFields(20272, 272, 11264, 0, 230272000)
	u["modelUsage"] = map[string]any{"grok-4.5-build": grokFields(20272, 272, 11264, 0, 230272000)}
	writeFile(t, filepath.Join(dir, "w", "s1", "updates.jsonl"),
		jsonLine(map[string]any{"timestamp": grokTS, "method": "_x.ai/session/update",
			"params": map[string]any{"sessionId": "s1", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": "SECRET-GROK-TEXT"}}}),
		grokTurn(grokTS, "s1", "prompt-1", u),
		grokTurn(grokTS, "s1", "prompt-1", u)) // the same turn written twice
	// chat_history and events logs are not usage records.
	writeFile(t, filepath.Join(dir, "w", "s1", "chat_history.jsonl"), grokTurn(grokTS, "s1", "prompt-9", grokFields(1, 1, 0, 0, 0)))
	o := opts(t, "", "", 7)
	o.GrokDir = dir
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	r := only(t, s)
	// inputTokens includes the cached part, so uncached = 20272 - 11264.
	if r.Harness != HarnessGrok || r.Model != "grok-4.5-build" || r.In != 9008 || r.Out != 272 || r.CacheRead != 11264 || r.Replies != 1 {
		t.Fatalf("row = %+v", r)
	}
	if !r.CostKnown || r.CostMicroUSD != 23027 {
		t.Fatalf("cost = %d known %v, want the reported 230272000 ticks = 23027 µUSD", r.CostMicroUSD, r.CostKnown)
	}
	if strings.Contains(jsonLine(s), "SECRET-GROK-TEXT") {
		t.Fatal("message text reached the scan")
	}
}

func TestGrokTurnWithoutModelUsageIsGrok(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "s", "updates.jsonl"), grokTurn(grokTS, "s1", "p1", grokFields(100, 10, 30, 20, 0)))
	o := opts(t, "", "", 7)
	o.GrokDir = dir
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if r := only(t, s); r.Model != "grok" || r.In != 50 || r.CacheRead != 30 || r.CacheWrite != 20 {
		t.Fatalf("row = %+v", r)
	}
}

func museEvent(id, run string, recordedUs int64, kind string, model any, usage map[string]any) string {
	return jsonLine(map[string]any{"schema_version": 1, "record_type": "event", "payload_type": "runtime.session",
		"payload_schema_version": 1, "id": id, "recorded_at": recordedUs, "stream": map[string]any{"kind": "session", "id": "session-1"},
		"payload": map[string]any{"source_run_record_id": run, "event": map[string]any{"kind": kind, "model": model, "usage": usage}}})
}

// museUs is 2026-11-22T10:00:00Z in microseconds.
const museUs = grokTS * 1_000_000

func TestMuseModelCompletedEventsAreRead(t *testing.T) {
	dir := t.TempDir()
	u := map[string]any{"input_tokens": 100, "cache_read_tokens": 60, "cache_write_tokens": 10, "output_tokens": 20, "reasoning_tokens": 8}
	writeFile(t, filepath.Join(dir, "2026", "11", "22", "session-1", "session.jsonl"),
		jsonLine(map[string]any{"schema_version": 1, "record_type": "event", "payload_type": "runtime.session", "payload_schema_version": 1,
			"id": "m", "recorded_at": museUs, "stream": map[string]any{"kind": "session", "id": "session-1"},
			"payload": map[string]any{"event": map[string]any{"kind": "user_message", "text": "SECRET-MUSE-TEXT"}}}),
		museEvent("envelope-1", "inference-1", museUs, "model_completed", "muse-wonder-full-1.0", u),
		museEvent("envelope-2", "inference-2", museUs+1, "automated_review_completed", map[string]any{"model_id": "muse-wonder-full-1.0"}, u))
	// A subagent's copy of the same run counts once.
	writeFile(t, filepath.Join(dir, "2026", "11", "22", "session-1", "subagent", "child-1", "session.jsonl"),
		museEvent("envelope-9", "inference-1", museUs, "model_completed", "muse-wonder-full-1.0", u))
	o := opts(t, "", "", 7)
	o.MuseDir = dir
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	r := only(t, s)
	// Both cache counters are inside input_tokens: uncached = 100 - 60 - 10.
	if r.Harness != HarnessMuse || r.Model != "muse-wonder-full-1.0" || r.In != 60 || r.Out != 40 || r.CacheRead != 120 || r.CacheWrite != 20 || r.Replies != 2 {
		t.Fatalf("row = %+v", r)
	}
	if strings.Contains(jsonLine(s), "SECRET-MUSE-TEXT") {
		t.Fatal("message text reached the scan")
	}
}

func TestMuseOtherEnvelopesAreNotUsage(t *testing.T) {
	dir := t.TempDir()
	u := map[string]any{"input_tokens": 5, "output_tokens": 5}
	bad := func(mut func(m map[string]any)) string {
		var m map[string]any
		_ = json.Unmarshal([]byte(museEvent("e", "r", museUs, "model_completed", "m1", u)), &m)
		mut(m)
		return jsonLine(m)
	}
	writeFile(t, filepath.Join(dir, "2026", "11", "22", "s", "session.jsonl"),
		bad(func(m map[string]any) { m["record_type"] = "snapshot" }),
		bad(func(m map[string]any) { m["payload_type"] = "runtime.other" }),
		bad(func(m map[string]any) { m["payload_schema_version"] = 2 }),
		bad(func(m map[string]any) { m["stream"] = map[string]any{"kind": "run", "id": "x"} }),
		museEvent("e2", "r2", museUs, "model_started", "m1", u))
	o := opts(t, "", "", 7)
	o.MuseDir = dir
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 0 {
		t.Fatalf("rows = %+v, want none", s.Rows)
	}
}

func TestNewHarnessesFollowTheSymlinkAndWindowRules(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "a.jsonl"), piSession("/w"),
		piReply("2026-11-22T09:00:02.000Z", "a1", "claude-sonnet-4-5", 10, 10, 0, 0, 0, "x"))
	if err := os.Symlink(outside, filepath.Join(dir, "--w--")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "--old--", "a.jsonl"), piSession("/w"),
		piReply("2026-10-01T09:00:02.000Z", "a1", "claude-sonnet-4-5", 10, 10, 0, 0, 0, "x"))
	s, err := Read(piOpts(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 0 {
		t.Fatalf("rows = %+v, want none (symlinked dir, old reply)", s.Rows)
	}
}

func TestDefaultOptionsFindTheNewHarnesses(t *testing.T) {
	home := t.TempDir()
	wintest.SetHome(t, home) // Windows: os.UserHomeDir reads USERPROFILE (G10 r5)
	for _, k := range []string{"PI_CODING_AGENT_SESSION_DIR", "PI_CODING_AGENT_DIR", "GROK_HOME", "XDG_DATA_HOME"} {
		t.Setenv(k, "")
	}
	o := DefaultOptions()
	if o.PiDir != filepath.Join(home, ".pi", "agent", "sessions") || o.GrokDir != filepath.Join(home, ".grok", "sessions") ||
		o.MuseDir != filepath.Join(home, ".local", "share", "muse", "sessions") {
		t.Fatalf("defaults: pi %q grok %q muse %q", o.PiDir, o.GrokDir, o.MuseDir)
	}
	t.Setenv("PI_CODING_AGENT_DIR", "/pa")
	t.Setenv("GROK_HOME", "/gh")
	t.Setenv("XDG_DATA_HOME", "/xd")
	if o = DefaultOptions(); o.PiDir != filepath.Join("/pa", "sessions") || o.GrokDir != filepath.Join("/gh", "sessions") ||
		o.MuseDir != filepath.Join("/xd", "muse", "sessions") {
		t.Fatalf("env: pi %q grok %q muse %q", o.PiDir, o.GrokDir, o.MuseDir)
	}
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "/ps")
	if o = DefaultOptions(); o.PiDir != filepath.Clean("/ps") {
		t.Fatalf("session dir: pi %q", o.PiDir)
	}
}

func TestTableNamesTheNewHarnessesAndWhatIsStillNotRead(t *testing.T) {
	s := ledgerScan()
	s.Harnesses = []string{"claude", "pi", "grok", "muse"}
	var b bytes.Buffer
	if err := WriteTable(&b, s, "model"); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"(Claude Code, Pi, Grok Build, Muse Code)", "Cursor", "Antigravity", "Kiro", "fx"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
}

// security-lead-rysh-code 15237 LOW-1: a corrupt reported cost is not kept,
// never converted past int64.
func TestACorruptReportedCostIsNotKept(t *testing.T) {
	pi := t.TempDir()
	writeFile(t, filepath.Join(pi, "--w--", "a.jsonl"), piSession("/w"),
		piReply("2026-11-22T09:00:02.000Z", "a1", "zz-unknown-model", 10, 10, 0, 0, 1e300, "x"))
	grok := t.TempDir()
	writeFile(t, filepath.Join(grok, "s", "updates.jsonl"), grokTurn(grokTS, "s1", "p1", map[string]any{
		"inputTokens": 10, "outputTokens": 10, "costUsdTicks": 1e300}))
	o := piOpts(t, pi)
	o.GrokDir = grok
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 2 {
		t.Fatalf("rows = %+v, want the pi and grok replies", s.Rows)
	}
	for _, r := range s.Rows {
		if r.CostKnown || r.CostMicroUSD != 0 || r.Replies != 1 {
			t.Errorf("row = %+v, want the tokens without a cost", r)
		}
	}
}
