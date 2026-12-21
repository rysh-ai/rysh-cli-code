// SPDX-License-Identifier: Apache-2.0

package main

// `rysh eval suite` (EVAL-SUITE, rysh-0.2.30; design 127 follow-on): runs every
// case in an evals folder on every --models entry through `rysh eval compare`
// (runCompare, seam agreed with founder-tools 2026-12-07) and writes one
// suite.json + suite.html naming the best model per case type. --schedule
// nightly installs a ##cron job that types the same line into a named pane
// every night.

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/eval"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
)

// errSuiteNotBuilt was the RED stub's refusal; nothing returns it now.
var errSuiteNotBuilt = errors.New("eval suite: not built yet (EVAL-SUITE RED)")

const (
	suiteMaxModels     = 8
	suiteSchemaVersion = 1
	suiteNightly       = "0 3 * * *"
	suiteDefaultOut    = ".rysh/eval-suite"
)

var (
	suitePaneRe    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
	suiteJobNameRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// suiteOptions are the parsed `rysh eval suite` flags.
type suiteOptions struct {
	Dir           string
	Models        []string
	MaxCostUSD    float64 // the whole suite's cap, split evenly across the cases
	MaxCostSet    bool
	Repeat        int
	Test          string
	Out           string
	Schedule      string // "" or "nightly"
	Pane          string // the pane a scheduled run is typed into; required with --schedule
	AllowUnpriced bool
	Timeout       time.Duration
}

// suiteCaseRecord is one case's outcome in suite.json.
type suiteCaseRecord struct {
	Case  string `json:"case"`
	Type  string `json:"type"`
	Code  int    `json:"code"`
	Error string `json:"error,omitempty"`
}

// suiteRecord is suite.json (schema_version 1).
type suiteRecord struct {
	SchemaVersion int                    `json:"schema_version"`
	Started       string                 `json:"started"`
	Models        []string               `json:"models"`
	CaseCapUSD    float64                `json:"case_cap_usd"`
	Cases         []suiteCaseRecord      `json:"cases"`
	Stats         []eval.SuiteModelStats `json:"stats"`
	Best          []eval.SuiteBest       `json:"best"`
	Limits        []string               `json:"limits"`
}

var suiteLimits = []string{
	"cost is the usage ledger's estimate, not a bill",
	"--max-cost is the whole suite's cap, split evenly across the cases; inside a case, compare splits its share across models x repeat",
	"a run the cap stopped is not counted: neither a pass nor a fail",
	"an unpriced model never ranks above a priced one with the same pass rate",
	"a handful of your own cases is not a benchmark: best means best on these cases, on this run",
	"runs are local only; there are no hosted runs",
}

const suiteUsage = `usage: rysh eval suite <evals-folder> --models <m1,m2,…> --max-cost <usd>
       [--repeat N] [--test "<cmd>"] [--out <folder>] [--timeout <dur>] [--allow-unpriced]
       [--schedule nightly --pane <name>]
  every case (a folder with task.md; type: in its frontmatter) runs on every model
  --max-cost is the cap for the whole suite, split evenly across the cases`

func parseSuiteArgs(args []string) (suiteOptions, error) {
	opts := suiteOptions{Repeat: 1, Timeout: runDefaultTimeout}
	usageErr := func(format string, a ...any) (suiteOptions, error) {
		return suiteOptions{}, fmt.Errorf("eval suite: "+format+"\n%s", append(a, progname.Rewrite(suiteUsage))...)
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func() (string, bool) {
			if i+1 >= len(args) {
				return "", false
			}
			i++
			return args[i], true
		}
		switch a {
		case "--models":
			v, ok := value()
			if !ok || v == "" {
				return usageErr("--models needs a comma list of model ids")
			}
			seen := map[string]bool{}
			for _, m := range strings.Split(v, ",") {
				switch {
				case m == "":
					return usageErr("--models has an empty entry")
				case !compareModelRe.MatchString(m):
					return usageErr("--models: %q is not a plain model id", m)
				case seen[m]:
					return usageErr("--models names %q twice", m)
				}
				seen[m] = true
				opts.Models = append(opts.Models, m)
			}
			if len(opts.Models) > suiteMaxModels {
				return usageErr("--models takes at most %d models", suiteMaxModels)
			}
		case "--repeat":
			v, ok := value()
			n, err := strconv.Atoi(v)
			if !ok || err != nil || n < 1 || n > compareMaxRepeat {
				return usageErr("--repeat must be 1..%d", compareMaxRepeat)
			}
			opts.Repeat = n
		case "--max-cost":
			v, ok := value()
			f, err := strconv.ParseFloat(v, 64)
			if !ok || err != nil || !(f > 0) || math.IsInf(f, 0) {
				return usageErr("--max-cost must be a positive amount in USD")
			}
			opts.MaxCostUSD, opts.MaxCostSet = f, true
		case "--test", "--out", "--schedule", "--pane", "--timeout":
			v, ok := value()
			if !ok || v == "" {
				return usageErr("%s needs a value", a)
			}
			switch a {
			case "--test":
				opts.Test = v
			case "--out":
				opts.Out = v
			case "--schedule":
				if v != "nightly" {
					return usageErr("--schedule takes nightly only")
				}
				opts.Schedule = v
			case "--pane":
				if !suitePaneRe.MatchString(v) || v == "active" {
					return usageErr("--pane must name one pane (a-z, 0-9, . _ -), not active: the job types its line there")
				}
				opts.Pane = v
			case "--timeout":
				d, err := time.ParseDuration(v)
				if err != nil || d <= 0 {
					return usageErr("invalid --timeout %q (want a positive Go duration, e.g. 90s, 10m)", v)
				}
				opts.Timeout = d
			}
		case "--allow-unpriced":
			opts.AllowUnpriced = true
		default:
			if strings.HasPrefix(a, "-") {
				return usageErr("unknown flag %s", a)
			}
			if opts.Dir != "" {
				return usageErr("one evals folder only (got %q and %q)", opts.Dir, a)
			}
			opts.Dir = a
		}
	}
	switch {
	case opts.Dir == "":
		return usageErr("name the evals folder")
	case len(opts.Models) == 0:
		return usageErr("give --models")
	case !opts.MaxCostSet:
		return usageErr("--max-cost is required: every model runs live on every case")
	case opts.Schedule != "" && opts.Pane == "":
		return usageErr("--schedule needs --pane <name>: the nightly job types its line into that pane")
	}
	return opts, nil
}

// shellWord single-quotes s for the scheduled shell line, refusing anything
// that could end the quotes or the line.
func shellWord(what, s string) (string, error) {
	if strings.ContainsAny(s, "'\n\r\x00") {
		return "", fmt.Errorf("eval suite: %s %q has a quote or a line break; it cannot go into a scheduled line", what, s)
	}
	return "'" + s + "'", nil
}

// suiteCronLine is the ##cron add line --schedule nightly installs: the same
// suite with absolute paths (the job runs in the pane's cwd), typed into the
// named pane at 03:00 every night.
func suiteCronLine(opts suiteOptions) (string, error) {
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return "", err
	}
	out := opts.Out
	if out == "" {
		out = suiteDefaultOut
	}
	if out, err = filepath.Abs(out); err != nil {
		return "", err
	}
	qDir, err := shellWord("the evals folder", dir)
	if err != nil {
		return "", err
	}
	qOut, err := shellWord("--out", out)
	if err != nil {
		return "", err
	}
	name := "eval-suite-" + strings.Trim(suiteJobNameRe.ReplaceAllString(filepath.Base(dir), "-"), "-")
	if len(name) > 48 {
		name = name[:48]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "##cron add %s %q --pane %s --mode shell rysh eval suite %s --models %s --max-cost %s --repeat %d --out %s",
		name, suiteNightly, opts.Pane, qDir, strings.Join(opts.Models, ","),
		strconv.FormatFloat(opts.MaxCostUSD, 'f', -1, 64), opts.Repeat, qOut)
	if opts.Timeout != runDefaultTimeout {
		fmt.Fprintf(&b, " --timeout %s", opts.Timeout)
	}
	if opts.AllowUnpriced {
		b.WriteString(" --allow-unpriced")
	}
	if opts.Test != "" {
		qTest, err := shellWord("--test", opts.Test)
		if err != nil {
			return "", err
		}
		b.WriteString(" --test " + qTest)
	}
	return b.String(), nil
}

// suiteRunPassed is one run's verdict: the --test command decides when there
// is one; otherwise every assertion must pass, and a case with none never
// passes (nothing was checked).
func suiteRunPassed(r compareRun) bool {
	if r.ExitCode != runExitDone {
		return false
	}
	if r.Test != nil {
		return r.Test.Verdict == "pass"
	}
	return r.AssertsTotal > 0 && r.AssertsPassed == r.AssertsTotal
}

// suiteRunsFromCompare turns one case's compare record into suite runs: the
// baseline (recorded numbers or the case's replay) and runs the cap stopped
// are left out (founder-tools 2026-12-07 points b, c).
func suiteRunsFromCompare(rec compareRecord, caseName, typ string) []eval.SuiteRun {
	var out []eval.SuiteRun
	for _, v := range rec.Variants {
		if v.Recorded || v.Name == compareBaselineName {
			continue
		}
		for _, r := range v.Runs {
			if r.Status == compareStatusCapped {
				continue
			}
			out = append(out, eval.SuiteRun{Case: caseName, Type: typ, Model: v.Model, Pass: suiteRunPassed(r),
				CostMicroUSD: r.CostMicroUSD, CostKnown: r.CostKnown, DurationMs: r.DurationMs})
		}
	}
	return out
}

// suiteCase is one loaded case folder.
type suiteCase struct {
	name, dir, typ string
}

// loadSuiteCases loads every case folder (one holding task.md) under dir, by
// name, so a bad case refuses the suite before anything runs or spends.
func loadSuiteCases(dir string) ([]suiteCase, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("eval suite: %w", err)
	}
	var out []suiteCase
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		cdir := filepath.Join(dir, e.Name())
		if _, err := os.Stat(filepath.Join(cdir, "task.md")); err != nil {
			continue
		}
		c, err := eval.LoadCase(cdir)
		if err != nil {
			return nil, fmt.Errorf("eval suite: case %s: %w", e.Name(), err)
		}
		typ := c.Type
		if typ == "" {
			typ = eval.UntypedCase
		}
		out = append(out, suiteCase{name: e.Name(), dir: cdir, typ: typ})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("eval suite: %s holds no case (a folder with task.md)", dir)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

// runSuite runs the suite and returns its record and the folder it was
// written to. Code: 0 every case ran in full, 4 the cap stopped runs, 1 a case
// failed to run (the record is still written).
func runSuite(opts suiteOptions, deps compareDeps, now time.Time) (suiteRecord, string, int, error) {
	cases, err := loadSuiteCases(opts.Dir)
	if err != nil {
		return suiteRecord{}, "", runExitError, err
	}
	var variants []compareVariant
	for i, m := range opts.Models {
		variants = append(variants, compareVariant{Name: "m" + strconv.Itoa(i+1), Model: m})
	}
	caseCap := opts.MaxCostUSD / float64(len(cases))
	rec := suiteRecord{SchemaVersion: suiteSchemaVersion, Started: now.UTC().Format(time.RFC3339),
		Models: append([]string(nil), opts.Models...), CaseCapUSD: caseCap, Cases: []suiteCaseRecord{},
		Limits: append([]string(nil), suiteLimits...)}
	var runs []eval.SuiteRun
	code := runExitDone
	for _, c := range cases {
		crec, ccode, err := runCompare(compareOptions{Recorded: c.dir, Variants: variants, Repeat: opts.Repeat,
			MaxCostUSD: caseCap, MaxCostSet: true, AllowUnpriced: opts.AllowUnpriced, Test: opts.Test,
			Timeout: opts.Timeout}, deps)
		cr := suiteCaseRecord{Case: c.name, Type: c.typ, Code: ccode}
		if err != nil {
			cr.Error = err.Error()
		}
		rec.Cases = append(rec.Cases, cr)
		runs = append(runs, suiteRunsFromCompare(crec, c.name, c.typ)...)
		switch {
		case err != nil || ccode == runExitError:
			code = runExitError
		case ccode == runExitBudget && code == runExitDone:
			code = runExitBudget
		}
		if suiteInterrupted(deps) {
			break // every later case would stop at once: say so in the record instead
		}
	}
	rec.Stats = eval.SuiteStats(runs)
	if rec.Stats == nil {
		rec.Stats = []eval.SuiteModelStats{}
	}
	rec.Best = eval.BestPerType(runs)
	if rec.Best == nil {
		rec.Best = []eval.SuiteBest{}
	}

	out := opts.Out
	if out == "" {
		out = suiteDefaultOut
	}
	recDir := filepath.Join(out, now.UTC().Format("2006-01-02T150405Z"))
	if err := os.MkdirAll(recDir, 0o755); err != nil {
		return rec, "", runExitError, fmt.Errorf("eval suite: %w", err)
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return rec, "", runExitError, err
	}
	if err := os.WriteFile(filepath.Join(recDir, "suite.json"), append(b, '\n'), 0o644); err != nil {
		return rec, "", runExitError, fmt.Errorf("eval suite: %w", err)
	}
	if err := os.WriteFile(filepath.Join(recDir, "suite.html"), []byte(suiteHTML(rec)), 0o644); err != nil {
		return rec, "", runExitError, fmt.Errorf("eval suite: %w", err)
	}
	if deps.Stdout != nil {
		writeSuiteBest(deps.Stdout, rec)
	}
	return rec, recDir, code, nil
}

func suiteInterrupted(deps compareDeps) bool {
	if deps.Interrupt == nil {
		return false
	}
	select {
	case <-deps.Interrupt:
		return true
	default:
		return false
	}
}

func writeSuiteBest(w io.Writer, rec suiteRecord) {
	fmt.Fprintln(w, "best model per type:")
	for _, b := range rec.Best {
		m := b.Model
		if m == "" {
			m = "none passed"
		}
		fmt.Fprintf(w, "  %s: %s\n", b.Type, m)
	}
}

// suiteHTML is the one-page read-out of a suite record; every value is escaped.
func suiteHTML(rec suiteRecord) string {
	e := html.EscapeString
	var b strings.Builder
	b.WriteString("<!doctype html>\n<html><head><meta charset=\"utf-8\"><title>rysh eval suite</title></head><body>\n")
	fmt.Fprintf(&b, "<h1>rysh eval suite</h1>\n<p>Started %s. Models: %s. Cap per case: $%.2f.</p>\n",
		e(rec.Started), e(strings.Join(rec.Models, ", ")), rec.CaseCapUSD)
	b.WriteString("<h2>Best model per type</h2>\n<table>\n<tr><th>type</th><th>model</th></tr>\n")
	for _, x := range rec.Best {
		m := x.Model
		if m == "" {
			m = "none passed"
		}
		fmt.Fprintf(&b, "<tr><td>%s</td><td>%s</td></tr>\n", e(x.Type), e(m))
	}
	b.WriteString("</table>\n<h2>Every model on every type</h2>\n<table>\n" +
		"<tr><th>type</th><th>model</th><th>passed</th><th>mean cost</th><th>mean time</th></tr>\n")
	for _, s := range rec.Stats {
		cost := fmt.Sprintf("$%.4f", float64(s.MeanCostMicroUSD)/1e6)
		if !s.CostKnown {
			cost += " (no price)"
		}
		fmt.Fprintf(&b, "<tr><td>%s</td><td>%s</td><td>%d/%d</td><td>%s</td><td>%s</td></tr>\n", e(s.Type), e(s.Model),
			s.Passed, s.Runs, e(cost), e((time.Duration(s.MeanDurationMs) * time.Millisecond).Round(time.Second).String()))
	}
	b.WriteString("</table>\n<h2>Cases</h2>\n<ul>\n")
	for _, c := range rec.Cases {
		line := fmt.Sprintf("%s (%s): exit %d", c.Case, c.Type, c.Code)
		if c.Error != "" {
			line += ": " + c.Error
		}
		fmt.Fprintf(&b, "<li>%s</li>\n", e(line))
	}
	b.WriteString("</ul>\n<h2>Limits</h2>\n<ul>\n")
	for _, l := range rec.Limits {
		fmt.Fprintf(&b, "<li>%s</li>\n", e(l))
	}
	b.WriteString("</ul>\n</body></html>\n")
	return b.String()
}

// runEvalSuite is `rysh eval suite` (main.go dispatches to it).
func runEvalSuite(cfg config.Config, configPath string, args []string) (int, error) {
	opts, err := parseSuiteArgs(args)
	if err != nil {
		return runExitError, err
	}
	if opts.Schedule != "" {
		line, err := suiteCronLine(opts)
		if err != nil {
			return runExitError, err
		}
		if err := runExecCmd(cfg, []string{"exec", "--", line}); err != nil {
			return runExitError, err
		}
		return runExitDone, nil
	}
	// One deps for the whole suite (founder-tools point d): one signal handler,
	// and after an interrupt every later case stops.
	deps, stop := newCompareDeps(cfg, configPath, os.Stdout)
	defer stop()
	_, recDir, code, err := runSuite(opts, deps, time.Now())
	if recDir != "" {
		fmt.Printf("suite record: %s\n", filepath.Join(recDir, "suite.json"))
	}
	return code, err
}
