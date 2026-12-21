// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/gin-gonic/gin"
)

// eval_suites_api.go — EVAL-DASH (rysh-0.2.30 row, plan 0.2.33): the eval
// dashboard's read of `rysh eval suite` records.
//
//	GET /api/control/eval-suites?days=7|30|90   (read, always; default 30)
//
// It reads <workspace>/.rysh/eval-suite/<stamp>/suite.json (the folder
// `rysh eval suite` writes by default), schema_version 1 only, and answers
// {version, ok, error?, days, skipped, records} with the records oldest first
// for the trend. Each stat gains cost_per_success_micro_usd (null at 0 passes
// or an unknown cost) and too_few_cases. Local and read-only: no symlink inside
// the records folder is followed, no file over evalSuiteMaxBytes is read,
// nothing leaves the machine.

// evalSuiteMaxBytes caps one suite.json read.
const evalSuiteMaxBytes = 1 << 20

// evalSuiteMaxRecords caps the records one answer reads (newest first).
const evalSuiteMaxRecords = 200

// evalSuiteMinCases is the case count per type below which a stat is marked
// too_few_cases: a best model on one or two cases says little.
const evalSuiteMinCases = 3

// evalSuiteStampRe is the record folder name `rysh eval suite` writes.
var evalSuiteStampRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{6}Z$`)

// evalSuiteFile is the part of suite.json (schema_version 1) the page reads.
type evalSuiteFile struct {
	SchemaVersion int      `json:"schema_version"`
	Started       string   `json:"started"`
	Models        []string `json:"models"`
	Cases         []struct {
		Type string `json:"type"`
	} `json:"cases"`
	Stats []struct {
		Type             string  `json:"type"`
		Model            string  `json:"model"`
		Runs             int     `json:"runs"`
		Passed           int     `json:"passed"`
		PassRate         float64 `json:"pass_rate"`
		MeanCostMicroUSD int64   `json:"mean_cost_micro_usd"`
		CostKnown        bool    `json:"cost_known"`
		MeanDurationMs   int64   `json:"mean_duration_ms"`
	} `json:"stats"`
	Best []evalSuiteBest `json:"best"`
}

type evalSuiteBest struct {
	Type  string `json:"type"`
	Model string `json:"model"`
}

type evalSuiteStat struct {
	Type                   string  `json:"type"`
	Model                  string  `json:"model"`
	Runs                   int     `json:"runs"`
	Passed                 int     `json:"passed"`
	PassRate               float64 `json:"pass_rate"`
	MeanCostMicroUSD       int64   `json:"mean_cost_micro_usd"`
	CostKnown              bool    `json:"cost_known"`
	MeanDurationMs         int64   `json:"mean_duration_ms"`
	CostPerSuccessMicroUSD *int64  `json:"cost_per_success_micro_usd"`
	TooFewCases            bool    `json:"too_few_cases"`
}

type evalSuiteRecord struct {
	Started    string          `json:"started"`
	Models     []string        `json:"models"`
	CaseCounts map[string]int  `json:"case_counts"`
	Stats      []evalSuiteStat `json:"stats"`
	Best       []evalSuiteBest `json:"best"`
	at         time.Time
}

func evalSuitesFail(c *gin.Context, code int, e string) {
	c.JSON(code, gin.H{"version": 1, "ok": false, "error": e})
}

func (s *Server) handleEvalSuites(c *gin.Context) {
	days := 30
	if vs, ok := c.GetQueryArray("days"); ok {
		switch {
		case len(vs) == 1 && vs[0] == "7":
			days = 7
		case len(vs) == 1 && vs[0] == "30":
			days = 30
		case len(vs) == 1 && vs[0] == "90":
			days = 90
		default:
			evalSuitesFail(c, http.StatusBadRequest, "days must be 7, 30 or 90")
			return
		}
	}
	ws, _ := s.workspaceInfo()
	records, skipped := []evalSuiteRecord{}, 0
	if ws != "" {
		records, skipped = readEvalSuites(filepath.Join(ws, ".rysh", "eval-suite"), time.Now().UTC().Add(-time.Duration(days)*24*time.Hour))
	}
	c.JSON(http.StatusOK, gin.H{"version": 1, "ok": true, "days": days, "skipped": skipped, "records": records})
}

// readEvalSuites reads the records started at or after since, oldest first.
// skipped counts record folders it could not use (unreadable, a link, too
// large, another schema); a missing root is no records.
func readEvalSuites(root string, since time.Time) ([]evalSuiteRecord, int) {
	out := []evalSuiteRecord{}
	entries, err := os.ReadDir(root)
	if err != nil {
		return out, 0
	}
	var stamps []string
	for _, e := range entries {
		if evalSuiteStampRe.MatchString(e.Name()) {
			stamps = append(stamps, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(stamps)))
	if len(stamps) > evalSuiteMaxRecords {
		stamps = stamps[:evalSuiteMaxRecords]
	}
	skipped := 0
	for _, name := range stamps {
		rec, ok := readEvalSuite(filepath.Join(root, name))
		if !ok {
			skipped++
			continue
		}
		if rec.at.Before(since) {
			continue
		}
		out = append(out, rec)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out, skipped
}

func readEvalSuite(dir string) (evalSuiteRecord, bool) {
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return evalSuiteRecord{}, false
	}
	p := filepath.Join(dir, "suite.json")
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > evalSuiteMaxBytes {
		return evalSuiteRecord{}, false
	}
	f, err := os.Open(p)
	if err != nil {
		return evalSuiteRecord{}, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, evalSuiteMaxBytes+1))
	if err != nil || len(b) > evalSuiteMaxBytes {
		return evalSuiteRecord{}, false
	}
	var sf evalSuiteFile
	if json.Unmarshal(b, &sf) != nil || sf.SchemaVersion != 1 {
		return evalSuiteRecord{}, false
	}
	at, err := time.Parse(time.RFC3339, sf.Started)
	if err != nil {
		return evalSuiteRecord{}, false
	}
	rec := evalSuiteRecord{Started: sf.Started, Models: sf.Models, CaseCounts: map[string]int{},
		Stats: []evalSuiteStat{}, Best: sf.Best, at: at}
	if rec.Models == nil {
		rec.Models = []string{}
	}
	if rec.Best == nil {
		rec.Best = []evalSuiteBest{}
	}
	for _, cs := range sf.Cases {
		rec.CaseCounts[cs.Type]++
	}
	for _, st := range sf.Stats {
		out := evalSuiteStat{Type: st.Type, Model: st.Model, Runs: st.Runs, Passed: st.Passed, PassRate: st.PassRate,
			MeanCostMicroUSD: st.MeanCostMicroUSD, CostKnown: st.CostKnown, MeanDurationMs: st.MeanDurationMs,
			TooFewCases: rec.CaseCounts[st.Type] < evalSuiteMinCases}
		if st.Passed > 0 && st.CostKnown {
			// The record keeps the mean; mean x runs is the total within runs micro-USD.
			v := st.MeanCostMicroUSD * int64(st.Runs) / int64(st.Passed)
			out.CostPerSuccessMicroUSD = &v
		}
		rec.Stats = append(rec.Stats, out)
	}
	return rec, true
}
