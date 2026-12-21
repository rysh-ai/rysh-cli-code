// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/usage"
)

// MORNING-REPORT step 1: the renderer and the file. The window is the night
// of 2026-12-05 to 2026-12-06; one run ended the day before and is not in it.

func dailyFixture() dailyReportInput {
	at := func(s string) time.Time {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			panic(err)
		}
		return t
	}
	return dailyReportInput{
		Date:  "2026-12-06",
		Since: at("2026-12-05T18:00:00Z"),
		Until: at("2026-12-06T07:00:00Z"),
		Runs: []dailyRun{
			{Recipe: "nightly-tests", Kind: "auto", Ended: at("2026-12-06T02:00:00Z"), OK: true, Cause: "done"},
			{Recipe: "deps-bump", Kind: "auto", Ended: at("2026-12-06T03:00:00Z"), OK: false, Cause: "aborted: go build failed"},
			{Recipe: "old-run", Kind: "auto", Ended: at("2026-12-05T12:00:00Z"), OK: true, Cause: "done"},
		},
		PRs: []dailyPR{
			{Repo: "acme/widgets", Number: 7, State: "open", Red: true, Title: "Fix the cache"},
			{Repo: "acme/widgets", Number: 9, State: "merged", Title: "Bump deps"},
		},
		CostMicroUSD: 1_250_000,
		Tokens:       42_000,
		Approvals: []dailyApproval{
			{Pane: "api", Tool: "Bash", Since: at("2026-12-06T04:00:00Z"), Command: "rm -rf build"},
		},
	}
}

// dailySection returns the body of "## name" up to the next "## " heading,
// and whether the heading is there.
func dailySection(text, name string) (string, bool) {
	_, rest, ok := strings.Cut(text, "## "+name+"\n")
	if !ok {
		return "", false
	}
	if i := strings.Index(rest, "\n## "); i >= 0 {
		rest = rest[:i]
	}
	return rest, true
}

func TestDailyReportCountsOvernightRuns(t *testing.T) {
	in := dailyFixture()
	dir := t.TempDir()
	path, err := writeDailyReport(dir, in)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "daily-2026-12-06.md"); path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if text != renderDailyReport(in) {
		t.Error("the file is not the rendered report")
	}

	last := -1
	for _, name := range []string{"runs", "prs", "failures", "cost", "approvals"} {
		i := strings.Index(text, "## "+name+"\n")
		if i < 0 || i < last {
			t.Fatalf("section %q missing or out of order:\n%s", name, text)
		}
		last = i
	}

	runs, _ := dailySection(text, "runs")
	if !strings.Contains(runs, "2 run(s): 1 ok, 1 failed") {
		t.Errorf("runs section lacks the count of the two overnight runs:\n%s", runs)
	}
	for _, want := range []string{"nightly-tests", "deps-bump"} {
		if !strings.Contains(runs, want) {
			t.Errorf("runs section lacks %q:\n%s", want, runs)
		}
	}
	if strings.Contains(text, "old-run") {
		t.Errorf("a run that ended before the window is in the report:\n%s", text)
	}

	prs, _ := dailySection(text, "prs")
	for _, want := range []string{"acme/widgets#7", "acme/widgets#9", "merged"} {
		if !strings.Contains(prs, want) {
			t.Errorf("prs section lacks %q:\n%s", want, prs)
		}
	}

	fails, _ := dailySection(text, "failures")
	for _, want := range []string{"deps-bump", "acme/widgets#7"} {
		if !strings.Contains(fails, want) {
			t.Errorf("failures section lacks %q (failed run, red PR):\n%s", want, fails)
		}
	}
	if strings.Contains(fails, "nightly-tests") || strings.Contains(fails, "acme/widgets#9") {
		t.Errorf("failures section names a run or PR that did not fail:\n%s", fails)
	}

	cost, _ := dailySection(text, "cost")
	if !strings.Contains(cost, usage.FormatUSD(1_250_000)) || !strings.Contains(cost, formatTokens(42_000)) {
		t.Errorf("cost section lacks %s over %s tokens:\n%s", usage.FormatUSD(1_250_000), formatTokens(42_000), cost)
	}

	appr, _ := dailySection(text, "approvals")
	if !strings.Contains(appr, "1 waiting") || !strings.Contains(appr, "api") || !strings.Contains(appr, "Bash") {
		t.Errorf("approvals section lacks the one waiting approval (pane api, tool Bash):\n%s", appr)
	}
}

func TestDailyReportCarriesNoScreenText(t *testing.T) {
	in := dailyFixture()
	// Free text the sources carry: a run's cause, a PR title, the command an
	// approval waits on. None may reach the report (design 074: counts and
	// names only), whatever it holds.
	in.Runs[1].Cause = "aborted: SCREEN-CAUSE-7f3a"
	in.PRs[0].Title = "SCREEN-TITLE-7f3a"
	in.Approvals[0].Command = "curl https://x.example/SCREEN-CMD-7f3a"

	path, err := writeDailyReport(t.TempDir(), in)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{renderDailyReport(in), string(b)} {
		// Not vacuous: the names are there.
		if _, ok := dailySection(text, "failures"); !ok || !strings.Contains(text, "deps-bump") || !strings.Contains(text, "acme/widgets#7") {
			t.Fatalf("the report lacks its sections or names:\n%s", text)
		}
		if strings.Contains(text, "7f3a") {
			t.Errorf("free text from a source reached the report:\n%s", text)
		}
	}
}

// A name from a source stays one plain line: a newline cannot open a section
// of its own, and a bidi override, a format character or a line separator
// cannot reorder or break the report around it (review hardening, GREEN step).
func TestDailyReportNamesStayOnOneLine(t *testing.T) {
	in := dailyFixture()
	for _, c := range []rune{0x0a, 0x202e, 0x2066, 0x200b, 0x2028, 0x2029} {
		in.Runs[1].Recipe = "deps" + string(c) + "## bump"
		text := renderDailyReport(in)
		if strings.ContainsRune(text, c) && c != 0x0a {
			t.Errorf("U+%04X from a recipe name reached the report", c)
		}
		if strings.Count(text, "\n## ") != 5 {
			t.Errorf("U+%04X: the report has %d sections, want 5:\n%s", c, strings.Count(text, "\n## "), text)
		}
		if !strings.Contains(text, "deps ## bump") {
			t.Errorf("U+%04X: the recipe name is not kept as one line:\n%s", c, text)
		}
	}
}
