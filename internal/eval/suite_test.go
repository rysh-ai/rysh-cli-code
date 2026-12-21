// SPDX-License-Identifier: Apache-2.0

package eval

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// EVAL-SUITE RED (rysh-0.2.30): the case type field and the best model per
// type. Best = the highest pass rate first; then a priced model before an
// unpriced one; then the lower mean cost; then the lower mean time; then the
// model name, so the answer never depends on input order.

func writeSuiteCase(t *testing.T, task string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "case")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "task.md"), []byte(task), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "expect.yaml"), []byte("files_changed: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCaseTypeFromFrontmatter(t *testing.T) {
	c, err := LoadCase(writeSuiteCase(t, "---\ntype: bugfix\nuntil: tests pass\n---\nFix the test."))
	if err != nil {
		t.Fatal(err)
	}
	if c.Type != "bugfix" || c.Until != "tests pass" || c.Prompt != "Fix the test." {
		t.Fatalf("case = type %q until %q prompt %q; want bugfix, tests pass, Fix the test.", c.Type, c.Until, c.Prompt)
	}
	c, err = LoadCase(writeSuiteCase(t, "Fix the test."))
	if err != nil {
		t.Fatal(err)
	}
	if c.Type != "" {
		t.Fatalf("a case with no frontmatter has type %q; want empty", c.Type)
	}
	// A type is a plain word: it lands in file names and a cron line's output.
	for _, bad := range []string{"a b", "../x", "Bug<fix>", "x\ny"} {
		if _, err := LoadCase(writeSuiteCase(t, "---\ntype: \""+bad+"\"\n---\nFix.")); err == nil {
			t.Errorf("type %q loaded; want a refusal", bad)
		}
	}
}

func sRun(c, typ, model string, pass bool, cost int64, ms int64) SuiteRun {
	return SuiteRun{Case: c, Type: typ, Model: model, Pass: pass, CostMicroUSD: cost, CostKnown: true, DurationMs: ms}
}

func TestSuiteBestModelPerType(t *testing.T) {
	runs := []SuiteRun{
		sRun("b1", "bugfix", "cheap", true, 10, 100), sRun("b2", "bugfix", "cheap", false, 10, 100),
		sRun("b1", "bugfix", "big", true, 90, 100), sRun("b2", "bugfix", "big", true, 90, 100),
		sRun("d1", "docs", "big", true, 90, 100), sRun("d1", "docs", "cheap", true, 10, 100),
		sRun("u1", "", "big", true, 90, 100),
	}
	want := []SuiteBest{{Type: "bugfix", Model: "big"}, {Type: "docs", Model: "cheap"}, {Type: UntypedCase, Model: "big"}}
	if got := BestPerType(runs); !reflect.DeepEqual(got, want) {
		t.Fatalf("BestPerType = %+v; want %+v", got, want)
	}
	// Input order does not change the answer.
	rev := make([]SuiteRun, len(runs))
	for i, r := range runs {
		rev[len(runs)-1-i] = r
	}
	if got := BestPerType(rev); !reflect.DeepEqual(got, want) {
		t.Fatalf("BestPerType (reversed input) = %+v; want %+v", got, want)
	}
	stats := SuiteStats(runs)
	wantStats := []SuiteModelStats{
		{Type: "bugfix", Model: "big", Runs: 2, Passed: 2, PassRate: 1, MeanCostMicroUSD: 90, CostKnown: true, MeanDurationMs: 100},
		{Type: "bugfix", Model: "cheap", Runs: 2, Passed: 1, PassRate: 0.5, MeanCostMicroUSD: 10, CostKnown: true, MeanDurationMs: 100},
		{Type: "docs", Model: "big", Runs: 1, Passed: 1, PassRate: 1, MeanCostMicroUSD: 90, CostKnown: true, MeanDurationMs: 100},
		{Type: "docs", Model: "cheap", Runs: 1, Passed: 1, PassRate: 1, MeanCostMicroUSD: 10, CostKnown: true, MeanDurationMs: 100},
		{Type: UntypedCase, Model: "big", Runs: 1, Passed: 1, PassRate: 1, MeanCostMicroUSD: 90, CostKnown: true, MeanDurationMs: 100},
	}
	if !reflect.DeepEqual(stats, wantStats) {
		t.Fatalf("SuiteStats = %+v; want %+v", stats, wantStats)
	}
}

func TestSuitePassBeatsCost(t *testing.T) {
	// A cheap model that fails loses to a costly one that passes.
	got := BestPerType([]SuiteRun{
		sRun("a", "bugfix", "cheap", false, 1, 10), sRun("b", "bugfix", "cheap", false, 1, 10),
		sRun("a", "bugfix", "big", true, 500, 900), sRun("b", "bugfix", "big", true, 500, 900),
	})
	if want := []SuiteBest{{Type: "bugfix", Model: "big"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("BestPerType = %+v; want %+v", got, want)
	}
	// No model passed: no best, never the cheapest failure.
	got = BestPerType([]SuiteRun{sRun("a", "docs", "cheap", false, 1, 10), sRun("a", "docs", "big", false, 500, 900)})
	if want := []SuiteBest{{Type: "docs", Model: ""}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("BestPerType (none passed) = %+v; want %+v", got, want)
	}
	// Same pass rate: an unpriced model (cost 0 because unknown) never beats a priced one.
	unpriced := sRun("a", "docs", "local", true, 0, 10)
	unpriced.CostKnown = false
	got = BestPerType([]SuiteRun{unpriced, sRun("a", "docs", "big", true, 500, 900)})
	if want := []SuiteBest{{Type: "docs", Model: "big"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("BestPerType (unpriced) = %+v; want %+v", got, want)
	}
	// Same pass rate and cost: the faster model.
	got = BestPerType([]SuiteRun{sRun("a", "docs", "slow", true, 5, 900), sRun("a", "docs", "fast", true, 5, 100)})
	if want := []SuiteBest{{Type: "docs", Model: "fast"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("BestPerType (time) = %+v; want %+v", got, want)
	}
}
