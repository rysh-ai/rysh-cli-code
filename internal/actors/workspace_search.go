// SPDX-License-Identifier: Apache-2.0

package actors

// workspace_search.go — E7-SRCH (out/e7-srch-design.md), the daemon half of
// chat search: the real chatsearch.Env (S-1 pane snapshots from each
// session's rysh-panes-<session> bucket, S-2 Claude/Codex transcripts of the
// panes whose agent session id rysh recorded, S-3 the shell history) and the
// ##search command. Read-only: nothing here writes a bucket, a transcript or
// a history file. Redaction and the caps live in internal/chatsearch.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/chatsearch"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// searchMaxFileBytes is how much of a transcript or history file's tail one
// search reads (chatsearch's own byte budget still applies on top).
const searchMaxFileBytes = 8 << 20

const searchUsage = "##search <query> [--all-sessions|--session <name>] [--pane <id>] [--regex] [--json]"

// searchPaneKV is the part of a pane bucket the search reads.
type searchPaneKV interface {
	Keys(opts ...nats.WatchOpt) ([]string, error)
	Get(key string) (nats.KeyValueEntry, error)
}

// searchPane is one pane's searchable state from its bucket.
type searchPane struct {
	ID     string
	Output string
	When   time.Time
	Meta   map[string]string
}

// readSearchPanes reads every pane snapshot in a pane bucket. Only two key
// shapes are read: "<pane>" (the snapshot) and "<pane>.meta" (the addressing
// sidecar, authoritative for meta). Every other key — "<pane>.private" above
// all — is never fetched.
func readSearchPanes(kv searchPaneKV) ([]searchPane, error) {
	keys, err := kv.Keys()
	if err != nil {
		if errors.Is(err, nats.ErrNoKeysFound) {
			return nil, nil
		}
		return nil, err
	}
	sort.Strings(keys)
	metas := map[string]map[string]string{}
	var ids []string
	for _, k := range keys {
		if id, ok := strings.CutSuffix(k, paneMetaKVSuffix); ok {
			if id == "" || strings.Contains(id, ".") {
				continue
			}
			e, err := kv.Get(k)
			if err != nil {
				continue
			}
			var m paneMetaKV
			if json.Unmarshal(e.Value(), &m) == nil {
				metas[id] = m.Meta
			}
			continue
		}
		if k == "" || strings.Contains(k, ".") {
			continue // .private and any other sidecar
		}
		ids = append(ids, k)
	}
	out := make([]searchPane, 0, len(ids))
	for _, id := range ids {
		e, err := kv.Get(id)
		if err != nil {
			continue
		}
		var snap domain.PaneSnapshot
		if json.Unmarshal(e.Value(), &snap) != nil || snap.ID != id {
			continue // not a pane snapshot (a registry record, say)
		}
		p := searchPane{ID: id, Output: snap.Output, When: e.Created(), Meta: snap.Meta}
		if m, ok := metas[id]; ok {
			p.Meta = m
		}
		out = append(out, p)
	}
	return out, nil
}

// readFileTail reads at most max bytes from the end of path, dropping a
// partial first line when it had to skip.
func readFileTail(path string, max int64) ([]byte, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	if !st.Mode().IsRegular() {
		return nil, time.Time{}, fmt.Errorf("not a regular file")
	}
	off := int64(0)
	if st.Size() > max {
		off = st.Size() - max
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, time.Time{}, err
	}
	data, err := io.ReadAll(io.LimitReader(f, max))
	if err != nil {
		return nil, time.Time{}, err
	}
	if off > 0 {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		} else {
			data = nil
		}
	}
	return data, st.ModTime(), nil
}

// eachJSONLine calls fn with each line of data.
func eachJSONLine(data []byte, fn func([]byte)) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), searchMaxFileBytes)
	for sc.Scan() {
		if l := bytes.TrimSpace(sc.Bytes()); len(l) > 0 && l[0] == '{' {
			fn(l)
		}
	}
}

// claudeTranscriptText is the user and assistant TEXT of a Claude session
// transcript, one message after another. Tool calls, tool results, thinking
// and meta records are left out (design S-2).
func claudeTranscriptText(path string) (string, error) {
	data, _, err := readFileTail(path, searchMaxFileBytes)
	if err != nil {
		return "", err
	}
	var parts []string
	eachJSONLine(data, func(l []byte) {
		var r struct {
			Type    string `json:"type"`
			IsMeta  bool   `json:"isMeta"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil || r.IsMeta || (r.Type != "user" && r.Type != "assistant") {
			return
		}
		var s string
		if json.Unmarshal(r.Message.Content, &s) == nil {
			if s != "" {
				parts = append(parts, s)
			}
			return
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(r.Message.Content, &blocks) != nil {
			return
		}
		for _, b := range blocks {
			if b.Type == "text" && b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
	})
	return strings.Join(parts, "\n"), nil
}

// codexRolloutText is the user and assistant text of a Codex rollout:
// response_item messages with role user or assistant only (no developer or
// system text, no function calls or their output).
func codexRolloutText(path string) (string, error) {
	data, _, err := readFileTail(path, searchMaxFileBytes)
	if err != nil {
		return "", err
	}
	var parts []string
	eachJSONLine(data, func(l []byte) {
		var r struct {
			Type    string `json:"type"`
			Payload struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"payload"`
		}
		if json.Unmarshal(l, &r) != nil || r.Type != "response_item" || r.Payload.Type != "message" {
			return
		}
		if r.Payload.Role != "user" && r.Payload.Role != "assistant" {
			return
		}
		for _, c := range r.Payload.Content {
			switch c.Type {
			case "input_text", "output_text", "text":
				if c.Text != "" {
					parts = append(parts, c.Text)
				}
			}
		}
	})
	return strings.Join(parts, "\n"), nil
}

// codexRolloutPath finds $CODEX_HOME/sessions/YYYY/MM/DD/rollout-*-<sid>.jsonl,
// the newest when more than one matches.
func codexRolloutPath(sid string) string {
	if !canonicalUUID(sid) {
		return ""
	}
	dir := codexSessionsDir()
	if dir == "" {
		return ""
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*", "*", "*", codexRolloutPrefix+"*-"+sid+".jsonl"))
	best, bestMod := "", int64(0)
	for _, m := range matches {
		st, err := os.Stat(m)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if mod := st.ModTime().UnixNano(); best == "" || mod > bestMod {
			best, bestMod = m, mod
		}
	}
	return best
}

// searchTranscripts reads the agent transcripts of the panes that recorded a
// Claude or Codex session id.
func searchTranscripts(panes []searchPane) []chatsearch.Text {
	var out []chatsearch.Text
	for _, p := range panes {
		if path := claudeTranscriptPath(strings.TrimSpace(p.Meta[metaClaudeSessionID])); path != "" {
			if body, err := claudeTranscriptText(path); err == nil && body != "" {
				out = append(out, chatsearch.Text{PaneID: p.ID, When: fileModTime(path), Body: body})
			}
		}
		if path := codexRolloutPath(strings.TrimSpace(p.Meta[metaCodexSessionID])); path != "" {
			if body, err := codexRolloutText(path); err == nil && body != "" {
				out = append(out, chatsearch.Text{PaneID: p.ID, When: fileModTime(path), Body: body})
			}
		}
	}
	return out
}

func fileModTime(path string) time.Time {
	st, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

// readSearchHistory reads a session's shell history, entries unescaped.
func readSearchHistory(path string) (chatsearch.Text, error) {
	if path == "" {
		return chatsearch.Text{}, nil
	}
	historyFileMu.Lock()
	data, mod, err := readFileTail(path, searchMaxFileBytes)
	historyFileMu.Unlock()
	if err != nil {
		if os.IsNotExist(err) {
			return chatsearch.Text{}, nil
		}
		return chatsearch.Text{}, err
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	for i, l := range lines {
		lines[i] = unescapeHistoryEntry(l)
	}
	return chatsearch.Text{When: mod, Body: strings.Join(lines, "\n")}, nil
}

// safeSessionName accepts a session name that can be part of a file name and
// a bucket name.
func safeSessionName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\`) && !strings.Contains(s, "..")
}

// chatSearchEnv wires chatsearch to this daemon. What reads actor state (the
// session name, the registered secrets, the bucket handle) is taken here, on
// the actor goroutine; the source funcs then only read NATS and files.
func (w *WorkspaceActor) chatSearchEnv() chatsearch.Env {
	cur := strings.TrimSpace(w.sessionName)
	if cur == "" {
		cur = "default"
	}
	curKV := w.paneKV
	nc := w.nc
	cfg := w.cfg
	curHistory := historyFilePath(cfg)
	var knownCur []string
	for _, k := range w.enumerableSecrets() {
		knownCur = append(knownCur, k.Value)
	}
	knownCur = append(knownCur, w.knownSecretValues()...)
	secrets := w.secrets

	var mu sync.Mutex
	paneCache := map[string][]searchPane{}
	var records map[string]session.Record
	loadRecords := func() map[string]session.Record {
		if records != nil {
			return records
		}
		records = map[string]session.Record{}
		if store, err := session.NewStore(cfg); err == nil {
			if list, err := store.List(); err == nil {
				for _, r := range list {
					records[r.Name] = r
				}
			}
		}
		return records
	}
	panesOf := func(name string) ([]searchPane, error) {
		mu.Lock()
		defer mu.Unlock()
		if p, ok := paneCache[name]; ok {
			return p, nil
		}
		if !safeSessionName(name) {
			return nil, fmt.Errorf("bad session name")
		}
		var kv searchPaneKV
		if name == cur && curKV != nil {
			kv = curKV
		} else {
			if nc == nil {
				return nil, fmt.Errorf("NATS connection not available")
			}
			js, err := nc.JetStream()
			if err != nil {
				return nil, err
			}
			b, err := js.KeyValue("rysh-panes-" + name)
			if err != nil {
				return nil, err
			}
			kv = b
		}
		p, err := readSearchPanes(kv)
		if err != nil {
			return nil, err
		}
		paneCache[name] = p
		return p, nil
	}

	return chatsearch.Env{
		CurrentSession: cur,
		Sessions: func(context.Context) ([]string, error) {
			mu.Lock()
			defer mu.Unlock()
			recs := loadRecords()
			out := make([]string, 0, len(recs))
			for n := range recs {
				out = append(out, n)
			}
			sort.Strings(out)
			return out, nil
		},
		Panes: func(_ context.Context, name string) ([]chatsearch.Text, error) {
			ps, err := panesOf(name)
			if err != nil {
				return nil, err
			}
			out := make([]chatsearch.Text, 0, len(ps))
			for _, p := range ps {
				out = append(out, chatsearch.Text{PaneID: p.ID, When: p.When, Body: p.Output})
			}
			return out, nil
		},
		Transcripts: func(_ context.Context, name string) ([]chatsearch.Text, error) {
			ps, err := panesOf(name)
			if err != nil {
				return nil, err
			}
			return searchTranscripts(ps), nil
		},
		History: func(_ context.Context, name string) (chatsearch.Text, error) {
			if name == cur {
				return readSearchHistory(curHistory)
			}
			if !safeSessionName(name) {
				return chatsearch.Text{}, fmt.Errorf("bad session name")
			}
			if curHistory != "" {
				p := filepath.Join(filepath.Dir(curHistory), name+".history")
				if _, err := os.Stat(p); err == nil {
					return readSearchHistory(p)
				}
			}
			mu.Lock()
			rec, ok := loadRecords()[name]
			mu.Unlock()
			if ok && strings.TrimSpace(rec.Path) != "" {
				return readSearchHistory(filepath.Join(rec.Path, ".rysh", "history", name+".history"))
			}
			return chatsearch.Text{}, nil
		},
		KnownSecrets: func(name string) []string {
			out := append([]string(nil), knownCur...)
			if name != cur && secrets != nil {
				out = append(out, knownSecretValuesIn(secrets, sanitizeScope(name))...)
			}
			return out
		},
	}
}

// runSearchCommand parses ##search's arguments, runs the search and prints the
// hits, one per line (or the Result as JSON with --json).
func runSearchCommand(ctx context.Context, out *strings.Builder, env chatsearch.Env, args []string) error {
	return runScopedSearchCommand(ctx, out, env, args, nil)
}

// runScopedSearchCommand is runSearchCommand with scope, when set, checking
// (and completing) the query before any source is read: an agent's search
// (workspace_search_scope.go).
func runScopedSearchCommand(ctx context.Context, out *strings.Builder, env chatsearch.Env, args []string, scope func(*chatsearch.Query) error) error {
	rest, all := extractBoolArg(args, "--all-sessions")
	rest, regex := extractBoolArg(rest, "--regex")
	rest, asJSON := extractBoolArg(rest, "--json")
	rest, pane := extractStringArg(rest, "--pane")
	rest, sess := extractStringArg(rest, "--session")
	query := unquoteSearchQuery(strings.Join(rest, " "))
	if query == "" || (all && sess != "") {
		ryshWriter(out).UsageLine(searchUsage)
		return fmt.Errorf("usage: %s", searchUsage)
	}
	q := chatsearch.Query{Text: query, Regex: regex, AllSessions: all, PaneID: pane, IncludeTranscripts: true}
	if sess != "" {
		q.Sessions = []string{sess}
	}
	if scope != nil {
		if err := scope(&q); err != nil {
			fmt.Fprintf(out, "search: %v\n", err)
			return err
		}
	}
	res, err := chatsearch.Search(ctx, env, q)
	if err != nil {
		fmt.Fprintf(out, "search: %v\n", err)
		return err
	}
	if asJSON {
		b, err := json.Marshal(res)
		if err != nil {
			return err
		}
		out.Write(b)
		out.WriteByte('\n')
		return nil
	}
	for _, h := range res.Hits {
		where := string(h.Source)
		if h.PaneID != "" {
			where += " " + shortID(h.PaneID)
		}
		fmt.Fprintf(out, "%s  %s  %s\n", h.Session, where, plainSnippet(h.Snippet))
	}
	fmt.Fprintf(out, "%d hit(s), %d source(s) read", len(res.Hits), res.Scanned)
	if res.Truncated {
		out.WriteString(", truncated (a cap was reached: narrow the query or the scope)")
	}
	out.WriteByte('\n')
	return nil
}

// unquoteSearchQuery drops one pair of matching quotes around the query.
func unquoteSearchQuery(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// plainSnippet makes a snippet one printable line: control characters (an
// escape sequence's ESC, a carriage return) become spaces.
func plainSnippet(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}
