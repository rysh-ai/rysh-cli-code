// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// OpenCode keeps its sessions in SQLite (opencode.db under its data dir,
// anomalyco/opencode packages/cli/src/database-path.ts). Its message rows
// hold the text in the same JSON column as the usage, so the reader never
// selects the column: sqlite itself sums the usage fields per day, model and
// directory, and only those sums come back. The one sqlite3 run is the fixed
// /usr/bin/sqlite3 (never a PATH lookup), in safe, read-only mode, with no
// init file and an empty environment.

// ErrNoSQLite: sqlite3 is not at its fixed path, so OpenCode is not read.
var ErrNoSQLite = errors.New("usagehist: no sqlite3 at its fixed path")

// errNoDB: the database is absent (or not a regular file): no records here.
var errNoDB = errors.New("usagehist: no opencode database")

// sqlitePath is the one sqlite3 the OpenCode reader runs.
var sqlitePath = "/usr/bin/sqlite3"

const (
	sqliteTimeout = 60 * time.Second
	sqliteMaxOut  = 32 << 20
)

// NotRead is a harness whose records were found but not read, and why.
type NotRead struct {
	Harness string `json:"harness"`
	Reason  string `json:"reason"`
}

// runSQLite runs one read-only query on db and returns its JSON rows.
func runSQLite(db, query string) ([]byte, error) {
	if fi, err := os.Lstat(sqlitePath); err != nil || !fi.Mode().IsRegular() {
		return nil, ErrNoSQLite
	}
	abs, err := filepath.Abs(db)
	if err != nil {
		return nil, errNoDB
	}
	if fi, err := os.Lstat(abs); err != nil || !fi.Mode().IsRegular() {
		return nil, errNoDB
	}
	ctx, cancel := context.WithTimeout(context.Background(), sqliteTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, sqlitePath, "-init", "/dev/null", "-safe", "-readonly", "-json", abs, query)
	cmd.Env = []string{}
	var out bytes.Buffer
	cmd.Stdout = &limitWriter{w: &out, n: sqliteMaxOut}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("usagehist: opencode query: %w", err)
	}
	return out.Bytes(), nil
}

type limitWriter struct {
	w io.Writer
	n int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.n {
		return 0, errors.New("usagehist: sqlite output over its cap")
	}
	l.n -= int64(len(p))
	return l.w.Write(p)
}

// openCodeSum is one row of a day-sum query: only these names come back.
type openCodeSum struct {
	Day   string  `json:"day"`
	Model string  `json:"model"`
	Cwd   string  `json:"cwd"`
	In    float64 `json:"i"`
	Out   float64 `json:"o"`
	Think float64 `json:"r"` // reasoning tokens, billed as output
	CR    float64 `json:"cr"`
	CW    float64 `json:"cw"`
	N     float64 `json:"n"`
	Cost  float64 `json:"cost"` // USD, as OpenCode reported it
}

const openCodeTables = `SELECT name FROM sqlite_master WHERE type='table' AND name IN ('session_message','session_v2','message')`

// openCodeQuery builds the day-sum query for the tables present. The V1
// table "message" is read only without the V2 "session_message": OpenCode
// copies every V1 message into V2, so reading both would count twice. The
// only values put in the text are the two integer bounds.
func openCodeQuery(tables map[string]bool, fromMs, toMs int64) string {
	sum := func(path string) string {
		return "SUM(COALESCE(json_extract(m.data,'" + path + "'),0))"
	}
	if tables["session_message"] {
		cwd, join := "''", ""
		if tables["session_v2"] {
			cwd, join = "COALESCE(s.directory,'')", " LEFT JOIN session_v2 s ON s.id = m.session_id"
		}
		return "SELECT date(m.time_created/1000,'unixepoch') AS day, COALESCE(json_extract(m.data,'$.model.id'),'') AS model, " + cwd + " AS cwd, " +
			sum("$.tokens.input") + " AS i, " + sum("$.tokens.output") + " AS o, " + sum("$.tokens.reasoning") + " AS r, " +
			sum("$.tokens.cache.read") + " AS cr, " + sum("$.tokens.cache.write") + " AS cw, COUNT(*) AS n, " + sum("$.cost") + " AS cost" +
			" FROM session_message m" + join +
			fmt.Sprintf(" WHERE m.type IN ('assistant','compaction') AND json_valid(m.data) AND m.time_created >= %d AND m.time_created <= %d", fromMs, toMs) +
			" GROUP BY 1, 2, 3"
	}
	if tables["message"] {
		return "SELECT date(m.time_created/1000,'unixepoch') AS day, COALESCE(json_extract(m.data,'$.modelID'),'') AS model, COALESCE(json_extract(m.data,'$.path.cwd'),'') AS cwd, " +
			sum("$.tokens.input") + " AS i, " + sum("$.tokens.output") + " AS o, " + sum("$.tokens.reasoning") + " AS r, " +
			sum("$.tokens.cache.read") + " AS cr, " + sum("$.tokens.cache.write") + " AS cw, COUNT(*) AS n, " + sum("$.cost") + " AS cost" +
			" FROM message m" +
			fmt.Sprintf(" WHERE json_valid(m.data) AND json_extract(m.data,'$.role') = 'assistant' AND m.time_created >= %d AND m.time_created <= %d", fromMs, toMs) +
			" GROUP BY 1, 2, 3"
	}
	return ""
}

// openCode reads the day sums into replies and reports whether the database
// was read; one it cannot read is a NotRead note, never an error of the
// whole scan.
func (r *reader) openCode() bool {
	q := r.o.SQLite
	if q == nil {
		q = runSQLite
	}
	notRead := func(err error) {
		switch {
		case errors.Is(err, errNoDB):
		case errors.Is(err, ErrNoSQLite):
			r.s.NotRead = append(r.s.NotRead, NotRead{Harness: HarnessOpenCode, Reason: "needs sqlite3 at " + sqlitePath})
		default:
			r.s.NotRead = append(r.s.NotRead, NotRead{Harness: HarnessOpenCode, Reason: "database unreadable"})
		}
	}
	out, err := q(r.o.OpenCodeDB, openCodeTables)
	if err != nil {
		notRead(err)
		return false
	}
	var names []struct {
		Name string `json:"name"`
	}
	if len(bytes.TrimSpace(out)) > 0 && json.Unmarshal(out, &names) != nil {
		notRead(errors.New("tables"))
		return false
	}
	tables := map[string]bool{}
	for _, n := range names {
		tables[n.Name] = true
	}
	query := openCodeQuery(tables, r.since.UnixMilli(), r.o.Now.UnixMilli())
	if query == "" {
		return false // no OpenCode message table in this database
	}
	out, err = q(r.o.OpenCodeDB, query)
	if err != nil {
		notRead(err)
		return false
	}
	var sums []openCodeSum
	if len(bytes.TrimSpace(out)) > 0 {
		if err := json.Unmarshal(out, &sums); err != nil {
			notRead(err)
			return false
		}
	}
	r.s.Files++
	for _, s := range sums {
		// sqlite bounded the rows by time already; a day outside the
		// window can only be a bad timestamp.
		if _, err := time.Parse(time.DateOnly, s.Day); err != nil || s.Day < r.s.From || s.Day > r.s.To {
			r.s.Unreadable++
			continue
		}
		r.codex = append(r.codex, reply{day: s.Day, harness: HarnessOpenCode, model: strings.TrimSpace(s.Model), cwd: s.Cwd,
			in: nonNeg(s.In), out: nonNeg(s.Out) + nonNeg(s.Think), cacheRead: nonNeg(s.CR), cacheWrite: nonNeg(s.CW),
			n: max(nonNeg(s.N), 1), reported: int64(max(s.Cost, 0)*1e6 + 0.5)})
	}
	return true
}

func nonNeg(f float64) int64 {
	if f <= 0 {
		return 0
	}
	return int64(f)
}

// openCodeDB is OpenCode's database path: $OPENCODE_DB (a relative name is
// under the data dir), else opencode.db under ${XDG_DATA_HOME:-~/.local/share}/opencode.
// "" when there is no home to put it under.
func openCodeDB(home string) string {
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		if home == "" {
			return ""
		}
		data = filepath.Join(home, ".local", "share")
	}
	data = filepath.Join(data, "opencode")
	name := os.Getenv("OPENCODE_DB")
	switch {
	case name == ":memory:":
		return "" // nothing is kept on disk
	case name == "":
		return filepath.Join(data, "opencode.db")
	case filepath.IsAbs(name):
		return name
	}
	return filepath.Join(data, name)
}
