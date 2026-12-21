// SPDX-License-Identifier: Apache-2.0

// Package usagehist reads the agent harnesses' own usage records on this
// machine (design 096, E6-HIST): Claude Code transcripts, Codex rollouts,
// OpenCode's database, and Pi, Grok Build and Muse Code sessions (T3-6b).
// A subscription login runs through the vendor CLI, where the governance proxy
// sees no token counts (G14), so these records are the only place its usage
// shows up.
//
// Only usage fields are decoded: every line goes into a struct that names the
// timestamp, model, ids, cwd and token counts, so message text, tool input and
// output are skipped by encoding/json and never kept, returned or logged.
// Files are read only when regular (never through a symlink), lines and files
// are byte-capped (security-lead ledger 493, UH-4), and model names are
// untrusted text (UH-2).
package usagehist

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/usage"
)

const (
	HarnessClaude   = "claude"
	HarnessCodex    = "codex"
	HarnessOpenCode = "opencode"
	HarnessPi       = "pi"
	HarnessGrok     = "grok"
	HarnessMuse     = "muse"

	// DefaultMaxLine is generous: one transcript line holds one content block,
	// and a tool call that writes a file carries the file.
	DefaultMaxLine = 16 << 20
	DefaultMaxFile = 1 << 30
	// maxDepth bounds the walk: projects/<p>/<s>/subagents/<f> for Claude Code,
	// sessions/<y>/<m>/<d>/<f> for Codex.
	maxDepth = 5
)

// safeModel is the model names a row keeps as they are (UH-2); anything else
// is "other".
var safeModel = regexp.MustCompile(`^[A-Za-z0-9._:/@-]{1,64}$`)

// Options says where to read and which days.
type Options struct {
	ClaudeDir string // ~/.claude/projects; "" = none
	CodexDir  string // $CODEX_HOME/sessions; "" = none
	// OpenCodeDB is OpenCode's SQLite database; "" = none. SQLite runs one
	// read-only query on it; nil = runSQLite (the fixed /usr/bin/sqlite3).
	OpenCodeDB string
	SQLite     func(db, query string) ([]byte, error)
	PiDir      string // Pi's sessions dir; "" = none
	GrokDir    string // $GROK_HOME/sessions; "" = none
	MuseDir    string // Muse Code's sessions dir; "" = none
	Days       int    // whole UTC days ending today; <= 0 means 30
	// Hours, when > 0, is a rolling window of the last Hours hours instead
	// of whole days (the 24 h view).
	Hours int
	Now   time.Time
	// WorkspaceOf maps a cwd to its workspace; nil = NewWorkspaceResolver().
	WorkspaceOf func(cwd string) string
	MaxLine     int64 // 0 = DefaultMaxLine
	MaxFile     int64 // 0 = DefaultMaxFile
}

// Row is one UTC day x harness x model x workspace.
type Row struct {
	Day          string `json:"day"`
	Harness      string `json:"harness"`
	Model        string `json:"model"`
	Workspace    string `json:"workspace"` // full path; never uploaded (design 096 T-1)
	In           int64  `json:"in_tokens"` // uncached input
	Out          int64  `json:"out_tokens"`
	CacheRead    int64  `json:"cache_read"`
	CacheWrite   int64  `json:"cache_write"`
	Replies      int64  `json:"replies"`
	CostMicroUSD int64  `json:"list_cost_micro_usd"` // list-price equivalent, not what was paid
	CostKnown    bool   `json:"cost_known"`
}

func (r Row) key() string { return r.Harness + "\x00" + r.Model + "\x00" + r.Workspace }

// Scan is what one Read found.
type Scan struct {
	From         string   `json:"from"` // UTC days, inclusive
	To           string   `json:"to"`
	Rows         []Row    `json:"rows"`
	Files        int      `json:"files"`
	Unreadable   int      `json:"unreadable_lines"`
	LongLines    int      `json:"long_lines"`
	SkippedFiles []string `json:"skipped_files,omitempty"` // over the file cap
	// Harnesses names the harnesses whose records were read.
	Harnesses []string `json:"harnesses,omitempty"`
	// Since is the start of an hours window (RFC 3339, UTC); "" for days.
	Since string `json:"since,omitempty"`
	// NotRead names harnesses whose records exist here but were not read.
	NotRead []NotRead `json:"not_read,omitempty"`
	// Limits are the newest subscription window readings a harness wrote.
	Limits []Limit `json:"limits,omitempty"`
	// ProxySaw holds the ledger's proxy rows of claude and codex panes (Join):
	// a cross-check of replies already counted in Rows, never added to a total.
	ProxySaw []Row `json:"proxy_saw,omitempty"`
	// Activity is agent-active seconds per UTC day (TEAM-INSIGHTS, activity.go);
	// it rides the usage upload only, so `cost history --json` is unchanged.
	Activity []ActivityDay `json:"-"`
}

type reply struct {
	day, harness, model, cwd       string
	in, out, cacheRead, cacheWrite int64
	n                              int64     // replies summed into this one (0 = 1)
	reported                       int64     // µUSD the harness itself reported (OpenCode, Pi, Grok)
	at                             time.Time // when it was written (zero for OpenCode day sums)
	src                            string    // the transcript it was read from (activity.go)
}

// Read scans the harnesses' records for the window.
func Read(o Options) (Scan, error) {
	if o.Days <= 0 {
		o.Days = 30
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	if o.WorkspaceOf == nil {
		o.WorkspaceOf = NewWorkspaceResolver()
	}
	if o.MaxLine <= 0 {
		o.MaxLine = DefaultMaxLine
	}
	if o.MaxFile <= 0 {
		o.MaxFile = DefaultMaxFile
	}
	today := o.Now.UTC().Truncate(24 * time.Hour)
	since := today.AddDate(0, 0, -(o.Days - 1))
	if o.Hours > 0 {
		since = o.Now.UTC().Add(-time.Duration(o.Hours) * time.Hour)
	}
	s := Scan{From: since.Truncate(24 * time.Hour).Format(time.DateOnly), To: today.Format(time.DateOnly)}
	if o.Hours > 0 {
		s.Since = since.Format(time.RFC3339)
	}
	r := &reader{o: o, since: since, s: &s, claude: map[string]reply{}, seen: map[string]bool{}, limits: map[string]Limit{}}
	if o.ClaudeDir != "" {
		if err := r.walk(o.ClaudeDir, r.claudeFile); err != nil {
			return s, err
		}
		r.found(HarnessClaude, o.ClaudeDir)
	}
	if o.CodexDir != "" {
		if err := r.walk(o.CodexDir, r.codexFile); err != nil {
			return s, err
		}
		r.found(HarnessCodex, o.CodexDir)
	}
	if o.OpenCodeDB != "" && r.openCode() {
		s.Harnesses = append(s.Harnesses, HarnessOpenCode)
	}
	if err := r.newKinds(); err != nil {
		return s, err
	}
	for _, rp := range r.claude {
		r.codex = append(r.codex, rp)
	}
	s.Rows = rows(r.codex, o.WorkspaceOf)
	s.Activity = activity(r.codex)
	s.Limits = r.sortedLimits()
	return s, nil
}

type reader struct {
	o      Options
	since  time.Time // the window's first instant: a UTC midnight, or now - Hours
	s      *Scan
	claude map[string]reply // (message id, request id) -> the reply's largest record
	seen   map[string]bool  // Pi, Grok and Muse reply keys already counted
	codex  []reply          // Codex events and OpenCode day sums, then every reply
	limits map[string]Limit // harness + window -> the newest reading
	file   string           // the file lines is reading
}

// found names a harness as read when its records directory is here.
func (r *reader) found(harness, dir string) {
	if fi, err := os.Lstat(filepath.Clean(dir)); err == nil && fi.IsDir() {
		r.s.Harnesses = append(r.s.Harnesses, harness)
	}
}

// walk visits regular *.jsonl files under root changed inside the window.
// WalkDir never follows a symlinked directory, and a symlinked file is not
// regular, so nothing outside root is read (UH-4).
func (r *reader) walk(root string, file func(string) error) error {
	return r.walkFiles(root, maxDepth, func(name string) bool { return strings.HasSuffix(name, ".jsonl") }, file)
}

// walkFiles is walk with its own depth bound and file-name test.
func (r *reader) walkFiles(root string, depth int, match func(name string) bool, file func(string) error) error {
	root = filepath.Clean(root)
	if fi, err := os.Lstat(root); err != nil || !fi.IsDir() {
		return nil // no records of this harness here
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable dir is skipped, never fatal
		}
		if d.IsDir() {
			if rel, _ := filepath.Rel(root, p); rel != "." && strings.Count(rel, string(filepath.Separator)) >= depth {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !match(d.Name()) {
			return nil
		}
		fi, err := d.Info()
		if err != nil || fi.ModTime().Before(r.since) {
			return nil
		}
		if fi.Size() > r.o.MaxFile {
			r.s.SkippedFiles = append(r.s.SkippedFiles, p)
			return nil
		}
		r.s.Files++
		return file(p)
	})
}

// lines calls fn for every line under MaxLine; a longer one is counted and
// skipped without being kept.
func (r *reader) lines(path string, fn func([]byte)) error {
	r.file = path
	defer func() { r.file = "" }()
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 64<<10)
	var line []byte
	long := false
	for {
		chunk, err := br.ReadSlice('\n')
		if !long {
			if int64(len(line)+len(chunk)) > r.o.MaxLine {
				long, line = true, line[:0]
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if long {
			r.s.LongLines++
		} else if l := bytes.TrimSpace(line); len(l) > 0 {
			fn(l)
		}
		line, long = line[:0], false
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return nil // a read error ends this file only
		}
	}
}

func (r *reader) day(ts time.Time) (string, bool) {
	if ts.IsZero() {
		return "", false
	}
	d := ts.UTC().Truncate(24 * time.Hour)
	if ts.Before(r.since) || d.After(r.o.Now.UTC()) {
		return "", false
	}
	return d.Format(time.DateOnly), true
}

// claudeRecord names only what is read; message content is never decoded.
type claudeRecord struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	RequestID string    `json:"requestId"`
	Cwd       string    `json:"cwd"`
	Message   struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			In         int64 `json:"input_tokens"`
			Out        int64 `json:"output_tokens"`
			CacheRead  int64 `json:"cache_read_input_tokens"`
			CacheWrite int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

var assistantMark = []byte(`"type":"assistant"`)

func (r *reader) claudeFile(path string) error {
	return r.lines(path, func(l []byte) {
		if !bytes.Contains(l, assistantMark) {
			return
		}
		var c claudeRecord
		if err := json.Unmarshal(l, &c); err != nil {
			r.s.Unreadable++
			return
		}
		u := c.Message.Usage
		if c.Type != "assistant" || u == nil || c.Message.ID == "" || c.Message.Model == "<synthetic>" {
			return
		}
		day, ok := r.day(c.Timestamp)
		if !ok {
			return
		}
		k := c.Message.ID + "\x00" + c.RequestID
		if old, seen := r.claude[k]; seen && old.out >= u.Out {
			return
		}
		r.claude[k] = reply{day: day, harness: HarnessClaude, model: c.Message.Model, cwd: c.Cwd, at: c.Timestamp, src: r.file,
			in: u.In, out: u.Out, cacheRead: u.CacheRead, cacheWrite: u.CacheWrite}
	})
}

type codexUsage struct {
	In     int64 `json:"input_tokens"`
	Cached int64 `json:"cached_input_tokens"`
	Out    int64 `json:"output_tokens"`
}

// codexRecord names only what is read; response items are never decoded.
type codexRecord struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Payload   struct {
		Type  string `json:"type"`
		Cwd   string `json:"cwd"`
		Model string `json:"model"`
		Info  *struct {
			Total *codexUsage `json:"total_token_usage"`
			Last  *codexUsage `json:"last_token_usage"`
		} `json:"info"`
		RateLimits *codexRateLimits `json:"rate_limits"`
	} `json:"payload"`
}

var codexMarks = [][]byte{[]byte(`"session_meta"`), []byte(`"turn_context"`), []byte(`"token_count"`)}

func (r *reader) codexFile(path string) error {
	var model, cwd string
	var prev codexUsage
	return r.lines(path, func(l []byte) {
		marked := false
		for _, m := range codexMarks {
			marked = marked || bytes.Contains(l, m)
		}
		if !marked {
			return
		}
		var c codexRecord
		if err := json.Unmarshal(l, &c); err != nil {
			r.s.Unreadable++
			return
		}
		if c.Type == "event_msg" && c.Payload.Type == "token_count" && c.Payload.RateLimits != nil {
			r.limit(HarnessCodex, "primary", c.Payload.RateLimits.Primary, c.Timestamp)
			r.limit(HarnessCodex, "secondary", c.Payload.RateLimits.Secondary, c.Timestamp)
		}
		switch {
		case c.Type == "session_meta":
			cwd = c.Payload.Cwd
		case c.Type == "turn_context":
			if c.Payload.Model != "" {
				model = c.Payload.Model
			}
			if c.Payload.Cwd != "" {
				cwd = c.Payload.Cwd
			}
		case c.Type == "event_msg" && c.Payload.Type == "token_count" && c.Payload.Info != nil:
			var d codexUsage
			if t := c.Payload.Info.Total; t != nil {
				d = codexUsage{In: t.In - prev.In, Cached: t.Cached - prev.Cached, Out: t.Out - prev.Out}
				prev = *t
			} else if last := c.Payload.Info.Last; last != nil {
				d = *last
			}
			if d.In <= 0 && d.Out <= 0 && d.Cached <= 0 {
				return // a repeated event: nothing new
			}
			day, ok := r.day(c.Timestamp)
			if !ok {
				return
			}
			r.codex = append(r.codex, reply{day: day, harness: HarnessCodex, model: model, cwd: cwd, at: c.Timestamp, src: r.file,
				in: max(d.In-d.Cached, 0), out: max(d.Out, 0), cacheRead: max(d.Cached, 0)})
		}
	})
}

func rows(rs []reply, workspaceOf func(string) string) []Row {
	byKey := map[string]*Row{}
	reported := map[*Row]int64{}
	for _, rp := range rs {
		model := rp.model
		if !safeModel.MatchString(model) {
			model = "other"
		}
		row := Row{Day: rp.day, Harness: rp.harness, Model: model, Workspace: workspaceOf(rp.cwd)}
		k := row.Day + "\x00" + row.key()
		if byKey[k] == nil {
			byKey[k] = &row
		}
		g := byKey[k]
		g.In += rp.in
		g.Out += rp.out
		g.CacheRead += rp.cacheRead
		g.CacheWrite += rp.cacheWrite
		g.Replies += max(rp.n, 1)
		reported[g] += rp.reported
	}
	out := make([]Row, 0, len(byKey))
	for _, g := range byKey {
		g.CostMicroUSD, g.CostKnown = usage.CostMicroUSD(g.Model, int(g.In), int(g.Out), int(g.CacheRead), int(g.CacheWrite))
		if !g.CostKnown && reported[g] > 0 {
			// No list price here, but the harness priced it (OpenCode's own
			// table): keep that figure rather than none.
			g.CostMicroUSD, g.CostKnown = reported[g], true
		}
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		return out[i].key() < out[j].key()
	})
	return out
}

// NewWorkspaceResolver maps a cwd to the rysh workspace root it lies under
// (a directory holding .rysh/, the home directory excepted: ~/.rysh is the
// user's own config), else its git top level, else the cwd itself. Answers
// are cached per cwd.
func NewWorkspaceResolver() func(string) string {
	home, _ := os.UserHomeDir()
	cache := map[string]string{}
	isDir := func(p string) bool {
		fi, err := os.Stat(p)
		return err == nil && fi.IsDir()
	}
	exists := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	return func(cwd string) string {
		if cwd == "" {
			return ""
		}
		if v, ok := cache[cwd]; ok {
			return v
		}
		ws, gitTop := "", ""
		for d := filepath.Clean(cwd); ; d = filepath.Dir(d) {
			if ws == "" && d != home && isDir(filepath.Join(d, ".rysh")) {
				ws = d
			}
			if gitTop == "" && exists(filepath.Join(d, ".git")) {
				gitTop = d
			}
			if p := filepath.Dir(d); p == d {
				break
			}
		}
		switch {
		case ws != "":
		case gitTop != "":
			ws = gitTop
		default:
			ws = filepath.Clean(cwd)
		}
		cache[cwd] = ws
		return ws
	}
}
