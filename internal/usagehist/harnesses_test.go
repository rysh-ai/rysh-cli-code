// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The scan names the harnesses whose records it read, so the view and the
// ledger join know what is counted.
func TestScanNamesTheHarnessesRead(t *testing.T) {
	claude := t.TempDir()
	writeFile(t, filepath.Join(claude, "p", "s.jsonl"), claudeReply("2026-11-21T10:00:00Z", "m1", "r1", "claude-sonnet-4-5", "/w", 1, 1, 0, 0, "x"))
	var qs []string
	o := opts(t, claude, filepath.Join(t.TempDir(), "absent"), 7)
	o.OpenCodeDB = "/x/opencode.db"
	o.SQLite = fakeSQLite(`[]`, nil, &qs)
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(s.Harnesses, ",") != "claude,opencode" {
		t.Fatalf("harnesses = %v, want claude,opencode (no codex dir here)", s.Harnesses)
	}
}

// An OpenCode pane's proxy rows are the same replies the reader counted, once
// OpenCode was read; when it was not, they are the only record and count.
func TestJoinCountsOpenCodeProxyRowsOnlyWhenOpenCodeWasNotRead(t *testing.T) {
	proxy := []LedgerDay{{Day: "2026-11-22", Source: "proxy", Harness: "opencode", In: 9, Calls: 1}}
	read := ledgerScan()
	read.Harnesses = []string{"claude", "opencode"}
	if got := Join(read, proxy, "/w"); len(got.Rows) != 1 || len(got.ProxySaw) != 1 {
		t.Fatalf("read: rows %+v saw %+v, want the proxy row as a cross-check only", got.Rows, got.ProxySaw)
	}
	notRead := ledgerScan()
	notRead.Harnesses = []string{"claude"}
	if got := Join(notRead, proxy, "/w"); len(got.Rows) != 2 || len(got.ProxySaw) != 0 {
		t.Fatalf("not read: rows %+v saw %+v, want the proxy row counted", got.Rows, got.ProxySaw)
	}
}

func TestTableNamesTheHarnessesAndWhatIsNotInIt(t *testing.T) {
	s := ledgerScan()
	s.Harnesses = []string{"claude", "codex"}
	s.NotRead = []NotRead{{Harness: HarnessOpenCode, Reason: "needs sqlite3 at /usr/bin/sqlite3"}}
	var b bytes.Buffer
	if err := WriteTable(&b, s, "model"); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"(Claude Code, Codex)", "OpenCode: not read (needs sqlite3 at /usr/bin/sqlite3)", "Cursor"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
}

func TestTableSaysTheRollingWindow(t *testing.T) {
	s := ledgerScan()
	s.Since = "2026-11-21T12:00:00Z"
	var b bytes.Buffer
	if err := WriteTable(&b, s, "model"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "last 24 h since 2026-11-21T12:00:00Z") {
		t.Fatalf("header does not say the rolling window:\n%s", b.String())
	}
}

func TestWriteLimitsShowsEachWindowAndItsReset(t *testing.T) {
	s := Scan{Limits: []Limit{{Harness: HarnessCodex, Window: "primary", WindowMinutes: 300, UsedPercent: 75,
		ResetsAt: time.Date(2026, 11, 22, 13, 0, 0, 0, time.UTC), ObservedAt: time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)}}}
	var b bytes.Buffer
	if err := WriteLimits(&b, s, now); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"Codex", "5 h", "75%", "2026-11-22T13:00:00Z", "1h ago"} {
		if !strings.Contains(out, want) {
			t.Errorf("limits lack %q:\n%s", want, out)
		}
	}
	b.Reset()
	if err := WriteLimits(&b, Scan{}, now); err != nil || !strings.Contains(b.String(), "no subscription limit readings") {
		t.Fatalf("empty limits: %v\n%s", err, b.String())
	}
}
