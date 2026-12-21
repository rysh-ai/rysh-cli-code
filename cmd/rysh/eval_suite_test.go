// SPDX-License-Identifier: Apache-2.0

package main

// EVAL-SUITE RED (rysh-0.2.30): `rysh eval suite <dir> --models a,b --max-cost
// <usd>` runs each case on each model through runCompare (seam agreed with
// founder-tools 2026-12-07: MaxCostSet, the recorded baseline is skipped, a
// capped run is not run, one deps for the whole suite) and names the best
// model per case type. The engine is the compare fake: no daemon, key or
// token.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/eval"
)

func TestSuiteArgs_Refusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no folder", []string{"--models", "a", "--max-cost", "1"}},
		{"no models", []string{"evals", "--max-cost", "1"}},
		{"empty model", []string{"evals", "--models", "a,,b", "--max-cost", "1"}},
		{"not a model id", []string{"evals", "--models", "a;rm -rf /", "--max-cost", "1"}},
		{"too many models", []string{"evals", "--models", "a,b,c,d,e,f,g,h,i", "--max-cost", "1"}},
		{"same model twice", []string{"evals", "--models", "a,a", "--max-cost", "1"}},
		{"no cap", []string{"evals", "--models", "a"}},
		{"zero cap", []string{"evals", "--models", "a", "--max-cost", "0"}},
		{"repeat too high", []string{"evals", "--models", "a", "--max-cost", "1", "--repeat", "6"}},
		{"weekly", []string{"evals", "--models", "a", "--max-cost", "1", "--schedule", "weekly", "--pane", "evals"}},
		{"schedule without pane", []string{"evals", "--models", "a", "--max-cost", "1", "--schedule", "nightly"}},
		{"schedule into the active pane", []string{"evals", "--models", "a", "--max-cost", "1", "--schedule", "nightly", "--pane", "active"}},
		{"unknown flag", []string{"evals", "--models", "a", "--max-cost", "1", "--live"}},
	} {
		_, err := parseSuiteArgs(tc.args)
		if err == nil {
			t.Errorf("%s: parsed; want a refusal", tc.name)
		} else if errors.Is(err, errSuiteNotBuilt) {
			t.Errorf("%s: refused only because suite is not built", tc.name)
		}
	}
}

func TestSuiteArgs_Parses(t *testing.T) {
	got, err := parseSuiteArgs([]string{"evals", "--models", "claude-haiku-5-5,claude-opus-5-5", "--max-cost", "4",
		"--repeat", "2", "--test", "go test ./...", "--out", "recs", "--schedule", "nightly", "--pane", "evals"})
	if err != nil {
		t.Fatal(err)
	}
	want := suiteOptions{Dir: "evals", Models: []string{"claude-haiku-5-5", "claude-opus-5-5"}, MaxCostUSD: 4, MaxCostSet: true,
		Repeat: 2, Test: "go test ./...", Out: "recs", Schedule: "nightly", Pane: "evals", Timeout: runDefaultTimeout}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseSuiteArgs = %+v; want %+v", got, want)
	}
}

func TestEvalSuiteScheduleInstallsCron(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "evals")
	out := filepath.Join(t.TempDir(), "recs")
	opts := suiteOptions{Dir: dir, Models: []string{"m1", "m2"}, MaxCostUSD: 4, MaxCostSet: true, Repeat: 1,
		Out: out, Schedule: "nightly", Pane: "evals", Timeout: runDefaultTimeout}
	line, err := suiteCronLine(opts)
	if err != nil {
		t.Fatal(err)
	}
	want := `##cron add eval-suite-evals "0 3 * * *" --pane evals --mode shell rysh eval suite '` + dir +
		`' --models m1,m2 --max-cost 4 --repeat 1 --out '` + out + `'`
	if line != want {
		t.Fatalf("cron line\n got %s\nwant %s", line, want)
	}
	opts.Test = "go test ./..."
	if line, err = suiteCronLine(opts); err != nil || !strings.HasSuffix(line, ` --test 'go test ./...'`) {
		t.Fatalf("cron line with --test = %q, %v; want it to end with --test 'go test ./...'", line, err)
	}
	// A relative folder is made absolute: the job runs in a pane's cwd, not here.
	rel := opts
	rel.Dir, rel.Out, rel.Test = "evals", "recs", ""
	if line, err = suiteCronLine(rel); err != nil || strings.Contains(line, " 'evals'") || strings.Contains(line, " 'recs'") {
		t.Fatalf("cron line for relative paths = %q, %v; want absolute paths", line, err)
	}
	// Nothing that could end the single-quoted words reaches the shell line.
	for _, bad := range []func(o *suiteOptions){
		func(o *suiteOptions) { o.Dir = dir + "'; rm -rf ~; '" },
		func(o *suiteOptions) { o.Out = out + "\nrm -rf ~" },
		func(o *suiteOptions) { o.Test = "go test ./... '; curl x" },
	} {
		o := opts
		bad(&o)
		if line, err := suiteCronLine(o); err == nil {
			t.Errorf("cron line %q built; want a refusal", line)
		}
	}
}

func TestSuiteRunsFromCompare(t *testing.T) {
	rec := compareRecord{Variants: []compareVariantRecord{
		{Name: compareBaselineName, Model: "rec", Recorded: true, Runs: []compareRun{{Status: "done", AssertsPassed: 1, AssertsTotal: 1, CostKnown: true}}},
		{Name: "m1", Model: "cheap", Runs: []compareRun{
			{Status: "done", AssertsPassed: 1, AssertsTotal: 1, CostMicroUSD: 10, CostKnown: true, DurationMs: 5},
			{Status: compareStatusCapped},
		}},
		{Name: "m2", Model: "big", Runs: []compareRun{
			{Status: "done", AssertsPassed: 1, AssertsTotal: 2, CostMicroUSD: 90, CostKnown: true, DurationMs: 9},
			{Status: "done", AssertsPassed: 0, AssertsTotal: 0, CostMicroUSD: 90, CostKnown: true, DurationMs: 9},
			{Status: "done", AssertsPassed: 2, AssertsTotal: 2, Test: &compareTestResult{Verdict: "fail"}, CostMicroUSD: 90, CostKnown: true},
			{Status: "done", AssertsPassed: 0, AssertsTotal: 1, Test: &compareTestResult{Verdict: "pass"}, CostMicroUSD: 90, CostKnown: true},
		}},
	}}
	got := suiteRunsFromCompare(rec, "c1", "bugfix")
	want := []eval.SuiteRun{
		{Case: "c1", Type: "bugfix", Model: "cheap", Pass: true, CostMicroUSD: 10, CostKnown: true, DurationMs: 5},
		{Case: "c1", Type: "bugfix", Model: "big", Pass: false, CostMicroUSD: 90, CostKnown: true, DurationMs: 9},
		{Case: "c1", Type: "bugfix", Model: "big", Pass: false, CostMicroUSD: 90, CostKnown: true, DurationMs: 9}, // no assertions = no pass
		{Case: "c1", Type: "bugfix", Model: "big", Pass: false, CostMicroUSD: 90, CostKnown: true},                // --test decides
		{Case: "c1", Type: "bugfix", Model: "big", Pass: true, CostMicroUSD: 90, CostKnown: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("suiteRunsFromCompare =\n%+v\nwant\n%+v", got, want)
	}
}

// writeSuiteCaseDir writes evals/<name>/ with a typed task.md, an expect.yaml
// that passes when the run's output says FIXED, and a recorded transcript.
func writeSuiteCaseDir(t *testing.T, evals, name, typ, prompt string) {
	t.Helper()
	d := filepath.Join(evals, name)
	if err := os.MkdirAll(filepath.Join(d, recordedDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	writeT(t, filepath.Join(d, "task.md"), "---\ntype: "+typ+"\n---\n"+prompt)
	writeT(t, filepath.Join(d, "expect.yaml"), "output_matches: [\"FIXED\"]\n")
	writeT(t, filepath.Join(d, recordedDirName, "transcript.jsonl"), `{"index":0,"kind":"turn","conv_len":1,"response":{"text":"done","stop_reason":"end_turn"}}`+"\n")
}

func TestSuiteRunsEachCaseOnEachModelAndNamesBest(t *testing.T) {
	repo, _ := compareRepo(t)
	evals := t.TempDir()
	writeSuiteCaseDir(t, evals, "fix-a", "bugfix", "fix bug A")
	writeSuiteCaseDir(t, evals, "doc-b", "docs", "document B")
	eng := newFakeCompareEngine(t)
	deps, _ := compareTestDeps(t, repo, eng)
	type seen struct{ prompt, model string }
	var live []seen
	var budgets []int64
	base := deps.Run
	deps.Run = func(req compareRunRequest) (compareRunResult, error) {
		res, err := base(req)
		if req.ReplayDir != "" {
			return res, err
		}
		model := os.Getenv("RYSH_MODEL")
		live = append(live, seen{req.Prompt, model})
		budgets = append(budgets, req.BudgetMicroUSD)
		// big fixes both; cheap fixes only the docs case; cheap costs less.
		if model == "big" || strings.Contains(req.Prompt, "document") {
			res.Result.Output = "FIXED"
		}
		if model == "cheap" {
			res.CostMicroUSD = 10000
		}
		return res, err
	}
	out := t.TempDir()
	opts := suiteOptions{Dir: evals, Models: []string{"cheap", "big"}, MaxCostUSD: 4, MaxCostSet: true, Repeat: 1,
		Out: out, Timeout: time.Minute}
	now := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	rec, recDir, code, err := runSuite(opts, deps, now)
	if err != nil {
		t.Fatalf("runSuite: %v", err)
	}
	if code != runExitDone {
		t.Fatalf("runSuite code %d; want %d", code, runExitDone)
	}
	if len(live) != 4 {
		t.Fatalf("live runs %+v; want 4 (2 cases x 2 models)", live)
	}
	for _, p := range []string{"fix bug A", "document B"} {
		for _, m := range []string{"cheap", "big"} {
			found := false
			for _, s := range live {
				found = found || (s.prompt == p && s.model == m)
			}
			if !found {
				t.Errorf("case %q never ran on model %q", p, m)
			}
		}
	}
	// The suite cap is split evenly across cases (4 USD / 2 cases), then compare
	// splits each case's share across its 2 variants: 1 USD per run.
	for _, b := range budgets {
		if b != 1000000 {
			t.Fatalf("run budgets %v micro-USD; want 1000000 each", budgets)
		}
	}
	if rec.CaseCapUSD != 2 {
		t.Fatalf("case cap %v; want 2", rec.CaseCapUSD)
	}
	wantBest := []eval.SuiteBest{{Type: "bugfix", Model: "big"}, {Type: "docs", Model: "cheap"}}
	if !reflect.DeepEqual(rec.Best, wantBest) {
		t.Fatalf("best = %+v; want %+v", rec.Best, wantBest)
	}
	if want := filepath.Join(out, "2026-12-08T030000Z"); recDir != want {
		t.Fatalf("record folder %q; want %q", recDir, want)
	}
	var onDisk suiteRecord
	b, err := os.ReadFile(filepath.Join(recDir, "suite.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk.SchemaVersion != suiteSchemaVersion || !reflect.DeepEqual(onDisk.Best, wantBest) || len(onDisk.Cases) != 2 {
		t.Fatalf("suite.json = %+v", onDisk)
	}
	if !strings.Contains(strings.Join(onDisk.Limits, "\n"), "not a benchmark") {
		t.Fatalf("suite.json limits %q; want the not-a-benchmark limit", onDisk.Limits)
	}
	page, err := os.ReadFile(filepath.Join(recDir, "suite.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Best model per type", "bugfix", "big", "docs", "cheap"} {
		if !strings.Contains(string(page), s) {
			t.Errorf("suite.html has no %q", s)
		}
	}
}
