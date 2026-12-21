// SPDX-License-Identifier: Apache-2.0

package eval

import "sort"

// EVAL-SUITE (rysh-0.2.30; design 127 follow-on): `rysh eval suite` runs every
// case on every model through `rysh eval compare` and names the best model per
// case type. This file is the ranking only; it runs nothing.

// UntypedCase is the type of a case whose task.md names none.
const UntypedCase = "untyped"

// SuiteRun is one live run of one case on one model. A run that never ran (the
// cost cap stopped it) is not a SuiteRun at all.
type SuiteRun struct {
	Case         string
	Type         string
	Model        string
	Pass         bool
	CostMicroUSD int64
	CostKnown    bool
	DurationMs   int64
}

// SuiteModelStats is one model on one case type.
type SuiteModelStats struct {
	Type             string  `json:"type"`
	Model            string  `json:"model"`
	Runs             int     `json:"runs"`
	Passed           int     `json:"passed"`
	PassRate         float64 `json:"pass_rate"`
	MeanCostMicroUSD int64   `json:"mean_cost_micro_usd"`
	CostKnown        bool    `json:"cost_known"` // false when any run had no price
	MeanDurationMs   int64   `json:"mean_duration_ms"`
}

// SuiteBest is the best model for one case type; Model is empty when no model
// passed any case of that type.
type SuiteBest struct {
	Type  string `json:"type"`
	Model string `json:"model"`
}

// SuiteStats groups runs by type and model, sorted by type then model.
func SuiteStats(runs []SuiteRun) []SuiteModelStats {
	type key struct{ typ, model string }
	type acc struct {
		runs, passed int
		cost, dur    int64
		allKnown     bool
	}
	accs := map[key]*acc{}
	for _, r := range runs {
		typ := r.Type
		if typ == "" {
			typ = UntypedCase
		}
		k := key{typ, r.Model}
		a := accs[k]
		if a == nil {
			a = &acc{allKnown: true}
			accs[k] = a
		}
		a.runs++
		if r.Pass {
			a.passed++
		}
		a.cost += r.CostMicroUSD
		a.dur += r.DurationMs
		a.allKnown = a.allKnown && r.CostKnown
	}
	out := make([]SuiteModelStats, 0, len(accs))
	for k, a := range accs {
		n := int64(a.runs)
		out = append(out, SuiteModelStats{Type: k.typ, Model: k.model, Runs: a.runs, Passed: a.passed,
			PassRate: float64(a.passed) / float64(a.runs), MeanCostMicroUSD: a.cost / n, CostKnown: a.allKnown,
			MeanDurationMs: a.dur / n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// better reports whether a ranks above b: the higher pass rate; then priced
// before unpriced (an unknown cost reads as 0 and must not win on it); then
// the lower mean cost; then the lower mean time; then the model name.
func better(a, b SuiteModelStats) bool {
	switch {
	case a.PassRate != b.PassRate:
		return a.PassRate > b.PassRate
	case a.CostKnown != b.CostKnown:
		return a.CostKnown
	case a.MeanCostMicroUSD != b.MeanCostMicroUSD:
		return a.MeanCostMicroUSD < b.MeanCostMicroUSD
	case a.MeanDurationMs != b.MeanDurationMs:
		return a.MeanDurationMs < b.MeanDurationMs
	}
	return a.Model < b.Model
}

// BestPerType names the best model per type, sorted by type. A type where no
// model passed a run has no best (Model "").
func BestPerType(runs []SuiteRun) []SuiteBest {
	best := map[string]SuiteModelStats{}
	var types []string
	for _, s := range SuiteStats(runs) {
		cur, ok := best[s.Type]
		if !ok {
			types = append(types, s.Type)
		}
		if !ok || better(s, cur) {
			best[s.Type] = s
		}
	}
	out := make([]SuiteBest, 0, len(types))
	for _, typ := range types { // already sorted: SuiteStats sorts by type
		b := SuiteBest{Type: typ}
		if s := best[typ]; s.Passed > 0 {
			b.Model = s.Model
		}
		out = append(out, b)
	}
	return out
}
