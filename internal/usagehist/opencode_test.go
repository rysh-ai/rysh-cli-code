// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSQLite answers every OpenCode query with out, and records the queries.
func fakeSQLite(out string, err error, got *[]string) func(db, query string) ([]byte, error) {
	return func(db, query string) ([]byte, error) {
		*got = append(*got, query)
		if err == nil && query == openCodeTables {
			return []byte(`[{"name":"session_message"},{"name":"session_v2"}]`), nil
		}
		return []byte(out), err
	}
}

// OpenCode keeps its records in SQLite: the reader asks sqlite for day sums of
// the usage fields only, so no message text ever reaches rysh.
func TestOpenCodeDaySumsBecomeRows(t *testing.T) {
	var qs []string
	o := opts(t, "", "", 7)
	o.OpenCodeDB = "/data/opencode/opencode.db"
	o.SQLite = fakeSQLite(`[{"day":"2026-11-21","model":"claude-sonnet-4-5","cwd":"/w/c","i":1000,"o":300,"r":50,"cr":200,"cw":10,"n":3,"cost":0.01}]`, nil, &qs)
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	r := only(t, s)
	if r.Harness != HarnessOpenCode || r.Model != "claude-sonnet-4-5" || r.Workspace != "/w/c" || r.Day != "2026-11-21" {
		t.Fatalf("row keys = %+v", r)
	}
	if r.In != 1000 || r.Out != 350 || r.CacheRead != 200 || r.CacheWrite != 10 || r.Replies != 3 {
		t.Fatalf("row = %+v, want in 1000, out 350 (300 + 50 reasoning), cache 200/10, 3 replies", r)
	}
	if !r.CostKnown || r.CostMicroUSD == 0 {
		t.Fatalf("a priced model must carry its list cost: %+v", r)
	}
	if len(qs) == 0 {
		t.Fatal("no query was sent to sqlite")
	}
	for _, q := range qs {
		if strings.Contains(q, "$.text") || strings.Contains(q, "$.content") || strings.Contains(q, "SELECT data") || strings.Contains(q, "select data") {
			t.Fatalf("a query names message text: %s", q)
		}
	}
}

// An unpriced model keeps OpenCode's own reported cost rather than nothing.
func TestOpenCodeUnpricedModelKeepsTheReportedCost(t *testing.T) {
	var qs []string
	o := opts(t, "", "", 7)
	o.OpenCodeDB = "/x/opencode.db"
	o.SQLite = fakeSQLite(`[{"day":"2026-11-21","model":"kimi-k2","cwd":"/w","i":10,"o":5,"r":0,"cr":0,"cw":0,"n":1,"cost":1.25}]`, nil, &qs)
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if r := only(t, s); !r.CostKnown || r.CostMicroUSD != 1_250_000 {
		t.Fatalf("row = %+v, want the reported $1.25", r)
	}
}

// No sqlite3 at its fixed path: the scan says OpenCode was not read; it never
// looks the tool up on PATH and never fails the whole read.
func TestOpenCodeWithoutSQLiteSaysSo(t *testing.T) {
	var qs []string
	o := opts(t, "", "", 7)
	o.OpenCodeDB = "/x/opencode.db"
	o.SQLite = fakeSQLite("", ErrNoSQLite, &qs)
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 0 || len(s.NotRead) != 1 || s.NotRead[0].Harness != HarnessOpenCode {
		t.Fatalf("scan = %+v, want no rows and one not-read note for opencode", s)
	}
}

func TestDefaultSQLiteIsAFixedPathNeverPATH(t *testing.T) {
	if sqlitePath != "/usr/bin/sqlite3" {
		t.Fatalf("sqlitePath = %q, want the fixed /usr/bin/sqlite3", sqlitePath)
	}
	old := sqlitePath
	sqlitePath = filepath.Join(t.TempDir(), "absent")
	defer func() { sqlitePath = old }()
	t.Setenv("PATH", t.TempDir())
	if _, err := runSQLite("/x.db", "SELECT 1"); !errors.Is(err, ErrNoSQLite) {
		t.Fatalf("err = %v, want ErrNoSQLite", err)
	}
}

// Real sqlite3 on a fixture database in OpenCode's schema: planted text in a
// user and an assistant message never appears in the scan.
func TestOpenCodeRealDatabase(t *testing.T) {
	if _, err := os.Stat(sqlitePath); err != nil {
		t.Skipf("no %s on this host", sqlitePath)
	}
	db := filepath.Join(t.TempDir(), "opencode.db")
	ms := func(ts string) int64 { tm, _ := time.Parse(time.RFC3339, ts); return tm.UnixMilli() }
	data := func(m map[string]any) string {
		b, _ := json.Marshal(m)
		return strings.ReplaceAll(string(b), "'", "''")
	}
	asst := func(model string, in, out, cr int) string {
		return data(map[string]any{"type": "assistant", "model": map[string]any{"id": model, "providerID": "anthropic"},
			"content": []any{map[string]any{"type": "text", "text": "PLANTED reply"}},
			"tokens":  map[string]any{"input": in, "output": out, "reasoning": 0, "cache": map[string]any{"read": cr, "write": 0}}, "cost": 0})
	}
	sql := strings.Join([]string{
		"CREATE TABLE session_v2 (id TEXT PRIMARY KEY, directory TEXT, path TEXT);",
		"CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, type TEXT, seq INTEGER, time_created INTEGER, time_updated INTEGER, data TEXT);",
		"INSERT INTO session_v2 VALUES ('ses_1', '/w/oc', '');",
		"INSERT INTO session_message VALUES ('msg_1','ses_1','user',1," + itoa(ms("2026-11-21T09:00:00Z")) + ",0,'" + data(map[string]any{"type": "user", "text": "PLANTED prompt"}) + "');",
		"INSERT INTO session_message VALUES ('msg_2','ses_1','assistant',2," + itoa(ms("2026-11-21T09:00:05Z")) + ",0,'" + asst("claude-sonnet-4-5", 100, 20, 7) + "');",
		"INSERT INTO session_message VALUES ('msg_3','ses_1','assistant',3," + itoa(ms("2026-11-21T09:01:00Z")) + ",0,'" + asst("claude-sonnet-4-5", 50, 10, 3) + "');",
		"INSERT INTO session_message VALUES ('msg_4','ses_1','assistant',4," + itoa(ms("2026-10-01T09:00:00Z")) + ",0,'" + asst("claude-sonnet-4-5", 999, 999, 0) + "');",
	}, "\n")
	cmd := exec.Command(sqlitePath, "-init", "/dev/null", db)
	cmd.Stdin = strings.NewReader(sql)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	o := opts(t, "", "", 7)
	o.OpenCodeDB = db
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	r := only(t, s)
	if r.Harness != HarnessOpenCode || r.Workspace != "/w/oc" || r.In != 150 || r.Out != 30 || r.CacheRead != 10 || r.Replies != 2 {
		t.Fatalf("row = %+v, want opencode /w/oc in 150 out 30 cache 10, 2 replies (the October one is outside the window)", r)
	}
	if b, _ := json.Marshal(s); strings.Contains(string(b), "PLANTED") {
		t.Fatalf("the scan carries OpenCode message text: %s", b)
	}
}

// The legacy V1 table is read only when the V2 table is absent: V2 holds a
// copy of every migrated V1 message, so reading both would count twice.
func TestOpenCodeLegacyTableOnlyWithoutV2(t *testing.T) {
	if _, err := os.Stat(sqlitePath); err != nil {
		t.Skipf("no %s on this host", sqlitePath)
	}
	db := filepath.Join(t.TempDir(), "opencode.db")
	ts := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC).UnixMilli()
	v1 := `{"role":"assistant","modelID":"claude-haiku-4-5","providerID":"anthropic","path":{"cwd":"/w/v1","root":"/w/v1"},"tokens":{"input":40,"output":4,"reasoning":1,"cache":{"read":0,"write":2}},"cost":0}`
	sql := "CREATE TABLE message (id TEXT PRIMARY KEY, session_id TEXT, time_created INTEGER, time_updated INTEGER, data TEXT);\n" +
		"INSERT INTO message VALUES ('m1','s1'," + itoa(ts) + ",0,'" + v1 + "');\n" +
		"INSERT INTO message VALUES ('m2','s1'," + itoa(ts) + ",0,'{\"role\":\"user\",\"modelID\":\"x\"}');\n"
	cmd := exec.Command(sqlitePath, "-init", "/dev/null", db)
	cmd.Stdin = strings.NewReader(sql)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	o := opts(t, "", "", 7)
	o.OpenCodeDB = db
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	r := only(t, s)
	if r.Model != "claude-haiku-4-5" || r.Workspace != "/w/v1" || r.In != 40 || r.Out != 5 || r.CacheWrite != 2 || r.Replies != 1 {
		t.Fatalf("row = %+v", r)
	}
	// With a V2 table present the V1 rows are not read.
	add := exec.Command(sqlitePath, "-init", "/dev/null", db)
	add.Stdin = strings.NewReader("CREATE TABLE session_v2 (id TEXT PRIMARY KEY, directory TEXT);\nCREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, type TEXT, seq INTEGER, time_created INTEGER, time_updated INTEGER, data TEXT);\n")
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	if s, err = Read(o); err != nil || len(s.Rows) != 0 {
		t.Fatalf("with V2 present: rows %+v err %v, want none (V1 is a copy)", s.Rows, err)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }
