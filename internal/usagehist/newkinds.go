// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"bytes"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Pi, Grok Build and Muse Code (T3-6b) keep JSONL records with usage on each
// model reply. Formats: Pi docs/session-format.md and message-types.md
// (earendil-works/pi); Grok's updates.jsonl and Muse's session.jsonl as
// T3 Code reads them (pingdotgg/t3code, format facts only). As for Claude
// Code and Codex, each line is decoded into a struct that names only the
// usage fields, so text, tool input and output are never kept.

// museDepth reaches sessions/<y>/<m>/<d>/<id>/subagent/<child>/session.jsonl.
const museDepth = 8

// newKinds reads the Pi, Grok and Muse records the options name.
func (r *reader) newKinds() error {
	kinds := []struct {
		harness, dir string
		depth        int
		match        func(string) bool
		file         func(string) error
	}{
		{HarnessPi, r.o.PiDir, maxDepth, func(n string) bool { return strings.HasSuffix(n, ".jsonl") }, r.piFile},
		// Only updates.jsonl carries usage; chat_history and events logs are
		// large and are not read.
		{HarnessGrok, r.o.GrokDir, maxDepth, func(n string) bool { return n == "updates.jsonl" }, r.grokFile},
		{HarnessMuse, r.o.MuseDir, museDepth, func(n string) bool { return n == "session.jsonl" }, r.museFile},
	}
	for _, k := range kinds {
		if k.dir == "" {
			continue
		}
		if err := r.walkFiles(k.dir, k.depth, k.match, k.file); err != nil {
			return err
		}
		r.found(k.harness, k.dir)
	}
	return nil
}

// add counts a reply once per key ("" = no key to dedupe on).
func (r *reader) add(key string, rp reply) {
	if key != "" {
		if r.seen[key] {
			return
		}
		r.seen[key] = true
	}
	r.codex = append(r.codex, rp)
}

// maxReportedUSD bounds one reply's reported cost: anything above it is a
// corrupt record, not kept (security-lead-rysh-code 15237 LOW-1).
const maxReportedUSD = 1e6

// usdMicro is a reported USD cost in µUSD; only a finite one in
// (0, maxReportedUSD] counts, so the int64 conversion never overflows.
func usdMicro(usd float64) int64 {
	if math.IsNaN(usd) || usd <= 0 || usd > maxReportedUSD {
		return 0
	}
	return int64(math.Round(usd * 1e6))
}

// piUsage: input is already uncached, reasoning is inside output.
type piUsage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
	Cost       *struct {
		Total float64 `json:"total"`
	} `json:"cost"`
}

// piRecord names only what is read; content and summaries are never decoded.
type piRecord struct {
	Type      string    `json:"type"`
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Cwd       string    `json:"cwd"`   // the session line
	Model     string    `json:"model"` // a usage entry
	Usage     *piUsage  `json:"usage"` // usage, compaction and branch_summary entries
	Message   *struct {
		Role          string   `json:"role"`
		Model         string   `json:"model"`
		ResponseModel string   `json:"responseModel"`
		Usage         *piUsage `json:"usage"`
	} `json:"message"`
}

var piMarks = [][]byte{[]byte(`"usage"`), []byte(`"type":"session"`)}

func (r *reader) piFile(path string) error {
	var cwd string
	return r.lines(path, func(l []byte) {
		if !bytes.Contains(l, piMarks[0]) && !bytes.Contains(l, piMarks[1]) {
			return
		}
		var p piRecord
		if err := json.Unmarshal(l, &p); err != nil {
			r.s.Unreadable++
			return
		}
		var u *piUsage
		var model string
		switch p.Type {
		case "session":
			cwd = p.Cwd
			return
		case "message":
			// A tool result carries usage when the tool did model work.
			if m := p.Message; m != nil && (m.Role == "assistant" || m.Role == "toolResult") {
				u, model = m.Usage, m.Model
				if m.ResponseModel != "" {
					model = m.ResponseModel
				}
			}
		case "usage":
			u, model = p.Usage, p.Model
		case "compaction", "branch_summary":
			u = p.Usage
		}
		if u == nil {
			return
		}
		var cost int64
		if u.Cost != nil {
			cost = usdMicro(u.Cost.Total)
		}
		in, out, cr, cw := max(u.Input, 0), max(u.Output, 0), max(u.CacheRead, 0), max(u.CacheWrite, 0)
		if in+out+cr+cw == 0 && cost == 0 {
			return
		}
		day, ok := r.day(p.Timestamp)
		if !ok {
			return
		}
		// A fork keeps its entries' ids and timestamps; short ids need the
		// timestamp and model to stay apart across sessions.
		key := "pi\x00" + p.ID + "\x00" + p.Timestamp.UTC().Format(time.RFC3339Nano) + "\x00" + model
		r.add(key, reply{day: day, harness: HarnessPi, model: model, cwd: cwd, at: p.Timestamp, src: r.file,
			in: in, out: out, cacheRead: cr, cacheWrite: cw, reported: cost})
	})
}

// grokUsage: inputTokens includes both cache counters; reasoning is inside
// outputTokens. A cost tick is 1e-10 USD.
type grokUsage struct {
	In         int64                `json:"inputTokens"`
	Out        int64                `json:"outputTokens"`
	CacheRead  int64                `json:"cachedReadTokens"`
	CacheWrite int64                `json:"cacheCreationTokens"`
	Ticks      float64              `json:"costUsdTicks"`
	ModelUsage map[string]grokUsage `json:"modelUsage"`
}

type grokRecord struct {
	Timestamp float64 `json:"timestamp"` // seconds, or ms when over 1e12
	Params    struct {
		SessionID string `json:"sessionId"`
		Meta      struct {
			AgentMs float64 `json:"agentTimestampMs"`
		} `json:"_meta"`
		Update struct {
			Kind     string     `json:"sessionUpdate"`
			PromptID string     `json:"prompt_id"`
			Usage    *grokUsage `json:"usage"`
		} `json:"update"`
	} `json:"params"`
}

var grokMark = []byte(`"turn_completed"`)

func (r *reader) grokFile(path string) error {
	return r.lines(path, func(l []byte) {
		if !bytes.Contains(l, grokMark) {
			return
		}
		var g grokRecord
		if err := json.Unmarshal(l, &g); err != nil {
			r.s.Unreadable++
			return
		}
		u := g.Params.Update.Usage
		if g.Params.Update.Kind != "turn_completed" || u == nil {
			return
		}
		ms := g.Params.Meta.AgentMs
		if ms <= 0 {
			ms = g.Timestamp
			if ms <= 1e12 {
				ms *= 1000
			}
		}
		if ms <= 0 || math.IsInf(ms, 0) || ms > 1e15 {
			return
		}
		ts := time.UnixMilli(int64(ms))
		day, ok := r.day(ts)
		if !ok {
			return
		}
		per := u.ModelUsage
		if len(per) == 0 {
			per = map[string]grokUsage{"grok": *u}
		}
		models := make([]string, 0, len(per))
		for m := range per {
			models = append(models, m)
		}
		sort.Strings(models)
		for _, m := range models {
			mu := per[m]
			cr, cw := max(mu.CacheRead, 0), max(mu.CacheWrite, 0)
			out := max(mu.Out, 0)
			in := max(mu.In-cr-cw, 0)
			if in+out+cr+cw == 0 {
				continue
			}
			key := "" // a turn without a prompt id cannot be told apart
			if g.Params.Update.PromptID != "" {
				key = "grok\x00" + g.Params.SessionID + "\x00" + g.Params.Update.PromptID + "\x00" + strconv.FormatInt(int64(ms), 10) + "\x00" + m
			}
			cost := usdMicro(mu.Ticks / 1e10)
			r.add(key, reply{day: day, harness: HarnessGrok, model: m, at: ts, src: r.file,
				in: in, out: out, cacheRead: cr, cacheWrite: cw, reported: cost})
		}
	})
}

// museUsage: both cache counters are inside input_tokens; reasoning is
// inside output_tokens. The cache read counter has had three names.
type museUsage struct {
	In          int64  `json:"input_tokens"`
	Out         int64  `json:"output_tokens"`
	CacheRead   *int64 `json:"cache_read_tokens"`
	CachedInput *int64 `json:"cached_input_tokens"`
	Cached      *int64 `json:"cached_tokens"`
	CacheWrite  int64  `json:"cache_write_tokens"`
}

type museRecord struct {
	Schema        int    `json:"schema_version"`
	RecordType    string `json:"record_type"`
	PayloadType   string `json:"payload_type"`
	PayloadSchema int    `json:"payload_schema_version"`
	ID            string `json:"id"`
	RecordedAt    int64  `json:"recorded_at"` // microseconds
	Stream        struct {
		Kind string `json:"kind"`
	} `json:"stream"`
	Payload struct {
		RunID string `json:"source_run_record_id"`
		Event struct {
			Kind  string          `json:"kind"`
			Model json.RawMessage `json:"model"` // a string or {"model_id": ...}
			Usage *museUsage      `json:"usage"`
		} `json:"event"`
	} `json:"payload"`
}

var museMarks = [][]byte{[]byte(`"model_completed"`), []byte(`"automated_review_completed"`)}

func museModel(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		ID string `json:"model_id"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.ID
	}
	return ""
}

func (r *reader) museFile(path string) error {
	return r.lines(path, func(l []byte) {
		if !bytes.Contains(l, museMarks[0]) && !bytes.Contains(l, museMarks[1]) {
			return
		}
		var m museRecord
		if err := json.Unmarshal(l, &m); err != nil {
			r.s.Unreadable++
			return
		}
		ev := m.Payload.Event
		if m.Schema != 1 || m.RecordType != "event" || m.PayloadType != "runtime.session" ||
			(m.PayloadSchema != 1 && m.PayloadSchema != 3) || m.Stream.Kind != "session" ||
			(ev.Kind != "model_completed" && ev.Kind != "automated_review_completed") || ev.Usage == nil {
			return
		}
		u := ev.Usage
		in := max(u.In, 0)
		var cr int64
		for _, c := range []*int64{u.CacheRead, u.CachedInput, u.Cached} {
			if c != nil {
				cr = *c
				break
			}
		}
		cr = min(max(cr, 0), in)
		cw := min(max(u.CacheWrite, 0), in-cr)
		out := max(u.Out, 0)
		if in+out == 0 || m.RecordedAt <= 0 {
			return
		}
		day, ok := r.day(time.UnixMicro(m.RecordedAt))
		if !ok {
			return
		}
		// An envelope can be copied into another session (a subagent's).
		key := m.Payload.RunID
		if key == "" {
			key = m.ID
		}
		if key != "" {
			key = "muse\x00" + key
		}
		r.add(key, reply{day: day, harness: HarnessMuse, model: museModel(ev.Model), at: time.UnixMicro(m.RecordedAt), src: r.file,
			in: in - cr - cw, out: out, cacheRead: cr, cacheWrite: cw})
	})
}
