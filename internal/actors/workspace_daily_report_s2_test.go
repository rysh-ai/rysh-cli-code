// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// MORNING-REPORT step 2: the runs come from run-history.jsonl, the report is
// due once a day after the configured hour, and ##report daily --now writes
// one at once.

func writeRunHistory(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadDailyRunsWindowAndOutcome(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run-history.jsonl")
	writeRunHistory(t, path,
		`{"started":"2026-12-05T20:00:00Z","ended":"2026-12-05T21:00:00Z","kind":"auto","recipe":"nightly-tests","cause":"done"}`,
		`{"started":"2026-12-04T20:00:00Z","ended":"2026-12-04T21:00:00Z","kind":"auto","recipe":"too-old","cause":"done"}`,
		`not json at all`,
		`{"started":"x","ended":"yesterday","kind":"auto","recipe":"bad-time","cause":"done"}`,
		`{"started":"2026-12-06T01:00:00Z","ended":"2026-12-06T02:00:00Z","kind":"plan","recipe":"deps-bump","cause":"aborted: go build failed"}`,
		`{"started":"2026-12-06T02:00:00Z","ended":"2026-12-06T03:00:00Z","kind":"auto","recipe":"docs","cause":"fulfilled"}`,
		`{"started":"2026-12-06T03:00:00Z","ended":"2026-12-06T04:00:00Z","kind":"auto","recipe":"flaky","cause":"unfulfilled: pass cap"}`,
		`{"started":"2026-12-06T08:00:00Z","ended":"2026-12-06T09:00:00Z","kind":"auto","recipe":"after-window","cause":"done"}`,
	)
	since := time.Date(2026, 12, 5, 7, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 6, 7, 0, 0, 0, time.UTC)
	runs := readDailyRuns(path, since, until)
	var got []string
	for _, r := range runs {
		got = append(got, r.Recipe+"/"+r.Kind+"/"+dailyResult(r.OK))
	}
	want := "nightly-tests/auto/ok deps-bump/plan/failed docs/auto/ok flaky/auto/failed"
	if strings.Join(got, " ") != want {
		t.Fatalf("runs = %q, want %q", strings.Join(got, " "), want)
	}
	if runs[1].Cause != "aborted: go build failed" || !runs[1].Ended.Equal(time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC)) {
		t.Fatalf("run 2 = %+v", runs[1])
	}
	if r := readDailyRuns(filepath.Join(t.TempDir(), "none.jsonl"), since, until); len(r) != 0 {
		t.Fatalf("a missing history gave %v", r)
	}
}

func TestDailyReportWindow(t *testing.T) {
	loc := time.FixedZone("UTC+3", 3*3600)
	at := 7*time.Hour + 30*time.Minute
	if _, _, _, due := dailyReportWindow(time.Date(2026, 12, 6, 7, 29, 0, 0, loc), at); due {
		t.Fatal("due before the hour")
	}
	date, since, until, due := dailyReportWindow(time.Date(2026, 12, 6, 7, 30, 0, 0, loc), at)
	if !due || date != "2026-12-06" {
		t.Fatalf("due %v date %q", due, date)
	}
	if !until.Equal(time.Date(2026, 12, 6, 7, 30, 0, 0, loc)) || !since.Equal(until.Add(-24*time.Hour)) {
		t.Fatalf("window %v to %v", since, until)
	}
	// Late in the day it is still that morning's report: the window does not move with the clock.
	date2, _, until2, due2 := dailyReportWindow(time.Date(2026, 12, 6, 23, 0, 0, 0, loc), at)
	if !due2 || date2 != "2026-12-06" || !until2.Equal(until) {
		t.Fatalf("late: due %v date %q until %v", due2, date2, until2)
	}
}

func TestWriteDailyReportOnceKeepsAMarker(t *testing.T) {
	dir := t.TempDir()
	in := dailyFixture()
	path, wrote, err := writeDailyReportOnce(dir, in)
	if err != nil || !wrote || path != filepath.Join(dir, "daily-2026-12-06.md") {
		t.Fatalf("first: %q %v %v", path, wrote, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".last-daily")); strings.TrimSpace(string(b)) != "2026-12-06" {
		t.Fatalf("marker %q", b)
	}
	if _, wrote, err = writeDailyReportOnce(dir, in); err != nil || wrote {
		t.Fatalf("second on the same date: wrote %v err %v", wrote, err)
	}
	in.Date = "2026-12-07"
	if _, wrote, err = writeDailyReportOnce(dir, in); err != nil || !wrote {
		t.Fatalf("next date: wrote %v err %v", wrote, err)
	}
}

func TestDailyReportCostUnknownIsSaid(t *testing.T) {
	in := dailyFixture()
	in.CostUnknown = true
	out := renderDailyReport(in)
	if !strings.Contains(out, "## cost\n\nunknown") || strings.Contains(out, "$") {
		t.Fatalf("an unreachable ledger must not read as a cost:\n%s", out)
	}
}

func TestReportDailyNowWritesTheFile(t *testing.T) {
	rd, wd := t.TempDir(), t.TempDir()
	now := time.Now()
	writeRunHistory(t, filepath.Join(wd, ".rysh", "automations", "run-history.jsonl"),
		`{"started":"`+now.Add(-2*time.Hour).UTC().Format(time.RFC3339)+`","ended":"`+now.Add(-time.Hour).UTC().Format(time.RFC3339)+`","kind":"auto","recipe":"nightly-tests","cause":"done"}`)
	reports := filepath.Join(rd, "reports")
	if err := os.MkdirAll(reports, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reports, ".last-daily"), []byte("1999-01-01\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &WorkspaceActor{cfg: config.Config{RyshDir: rd, WorkingDirectory: wd}, sessionName: "s1"}
	var out strings.Builder
	w.handleReportCommand(&out, "pA", []string{"daily", "--now"})
	path := filepath.Join(reports, "daily-"+now.Format("2006-01-02")+".md")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no report: %v (output %q)", err, out.String())
	}
	if !strings.Contains(string(b), "nightly-tests (auto) ok") || !strings.Contains(string(b), "## cost\n\nunknown") {
		t.Fatalf("report:\n%s", b)
	}
	if !strings.Contains(out.String(), path) {
		t.Fatalf("output %q does not name %s", out.String(), path)
	}
	// --now is the user's own look: the once-a-day marker stays as it was.
	if m, _ := os.ReadFile(filepath.Join(reports, ".last-daily")); string(m) != "1999-01-01\n" {
		t.Fatalf("marker moved to %q", m)
	}
	out.Reset()
	w.handleReportCommand(&out, "pA", []string{"weekly"})
	if !strings.Contains(out.String(), "##report daily") {
		t.Fatalf("an unknown report gives no usage: %q", out.String())
	}
}
