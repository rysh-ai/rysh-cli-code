// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// EVAL-DASH: GET /api/control/eval-suites reads the `rysh eval suite` records
// under <workspace>/.rysh/eval-suite/<stamp>/suite.json, read-only.

type evalSuitesBody struct {
	Version int    `json:"version"`
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	Days    int    `json:"days"`
	Skipped int    `json:"skipped"`
	Records []struct {
		Started    string         `json:"started"`
		Models     []string       `json:"models"`
		CaseCounts map[string]int `json:"case_counts"`
		Best       []struct {
			Type  string `json:"type"`
			Model string `json:"model"`
		} `json:"best"`
		Stats []struct {
			Type                   string `json:"type"`
			Model                  string `json:"model"`
			Runs                   int    `json:"runs"`
			Passed                 int    `json:"passed"`
			CostKnown              bool   `json:"cost_known"`
			CostPerSuccessMicroUSD *int64 `json:"cost_per_success_micro_usd"`
			TooFewCases            bool   `json:"too_few_cases"`
		} `json:"stats"`
	} `json:"records"`
}

// suiteJSON is a schema_version 1 suite.json as `rysh eval suite` writes it.
func suiteJSON(started string, schema int, stats string, cases string) string {
	return `{"schema_version":` + itoa(schema) + `,"started":"` + started + `","models":["model-a","model-b"],"case_cap_usd":1,` +
		`"cases":[` + cases + `],"stats":[` + stats + `],"best":[{"type":"bugfix","model":"model-a"}],"limits":["x"]}`
}

func writeSuite(t *testing.T, ws, stamp, body string) {
	t.Helper()
	dir := filepath.Join(ws, ".rysh", "eval-suite", stamp)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "suite.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func getEvalSuites(t *testing.T, ws, query string) (*httptest.ResponseRecorder, evalSuitesBody) {
	t.Helper()
	s, _, r := newControlTestServer(t)
	s.SetWorkspaceInfo(ws, "")
	req := httptest.NewRequest(http.MethodGet, "/api/control/eval-suites"+query, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var body evalSuitesBody
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w, body
}

const threeBugfixCases = `{"case":"c1","type":"bugfix","code":0},{"case":"c2","type":"bugfix","code":0},{"case":"c3","type":"bugfix","code":0},{"case":"d1","type":"docs","code":0}`

func TestEvalSuitesReadsRecords(t *testing.T) {
	ws := t.TempDir()
	now := time.Now().UTC()
	older := now.Add(-48 * time.Hour).Format(time.RFC3339)
	newer := now.Add(-1 * time.Hour).Format(time.RFC3339)
	stats := `{"type":"bugfix","model":"model-a","runs":3,"passed":3,"pass_rate":1,"mean_cost_micro_usd":20000,"cost_known":true,"mean_duration_ms":1000},` +
		`{"type":"docs","model":"model-a","runs":1,"passed":1,"pass_rate":1,"mean_cost_micro_usd":5000,"cost_known":true,"mean_duration_ms":10}`
	writeSuite(t, ws, "2026-12-01T030000Z", suiteJSON(newer, 1, stats, threeBugfixCases))
	writeSuite(t, ws, "2026-11-30T030000Z", suiteJSON(older, 1, stats, threeBugfixCases))
	writeSuite(t, ws, "2026-11-29T030000Z", suiteJSON(newer, 2, stats, threeBugfixCases)) // unknown schema: skipped
	writeSuite(t, ws, "2026-11-28T030000Z", `not json`)                                   // unreadable: skipped
	writeSuite(t, ws, "2026-10-01T030000Z", suiteJSON(now.Add(-60*24*time.Hour).Format(time.RFC3339), 1, stats, threeBugfixCases))

	w, body := getEvalSuites(t, ws, "")
	if w.Code != http.StatusOK || !body.OK || body.Version != 1 || body.Days != 30 {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if len(body.Records) != 2 || body.Skipped != 2 {
		t.Fatalf("records %d skipped %d; want 2 and 2 (the 60-day-old one is outside the window): %s", len(body.Records), body.Skipped, w.Body.String())
	}
	if body.Records[0].Started != older || body.Records[1].Started != newer {
		t.Errorf("records not oldest first: %q, %q", body.Records[0].Started, body.Records[1].Started)
	}
	r := body.Records[1]
	if len(r.Best) != 1 || r.Best[0].Model != "model-a" || r.CaseCounts["bugfix"] != 3 || r.CaseCounts["docs"] != 1 {
		t.Errorf("best %+v case counts %v", r.Best, r.CaseCounts)
	}
	for _, st := range r.Stats {
		switch st.Type {
		case "bugfix":
			if st.CostPerSuccessMicroUSD == nil || *st.CostPerSuccessMicroUSD != 20000 || st.TooFewCases {
				t.Errorf("bugfix: cost per success %v too few %v; want 20000, false", st.CostPerSuccessMicroUSD, st.TooFewCases)
			}
		case "docs":
			if !st.TooFewCases {
				t.Errorf("docs has 1 case; want too_few_cases")
			}
		}
	}

	if w, body := getEvalSuites(t, ws, "?days=90"); w.Code != http.StatusOK || len(body.Records) != 3 {
		t.Errorf("days=90: status %d records %d; want 3", w.Code, len(body.Records))
	}
}

func TestEvalSuitesCostPerSuccessZeroPasses(t *testing.T) {
	ws := t.TempDir()
	started := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	stats := `{"type":"bugfix","model":"model-b","runs":3,"passed":0,"pass_rate":0,"mean_cost_micro_usd":9000,"cost_known":true,"mean_duration_ms":1},` +
		`{"type":"bugfix","model":"model-c","runs":2,"passed":1,"pass_rate":0.5,"mean_cost_micro_usd":0,"cost_known":false,"mean_duration_ms":1},` +
		`{"type":"bugfix","model":"model-a","runs":4,"passed":2,"pass_rate":0.5,"mean_cost_micro_usd":3000,"cost_known":true,"mean_duration_ms":1}`
	writeSuite(t, ws, "2026-12-01T030000Z", suiteJSON(started, 1, stats, threeBugfixCases))
	w, body := getEvalSuites(t, ws, "?days=7")
	if w.Code != http.StatusOK || len(body.Records) != 1 {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	got := map[string]*int64{}
	for _, st := range body.Records[0].Stats {
		got[st.Model] = st.CostPerSuccessMicroUSD
	}
	if got["model-b"] != nil {
		t.Errorf("0 passes: cost per success %d; want null", *got["model-b"])
	}
	if got["model-c"] != nil {
		t.Errorf("unpriced: cost per success %d; want null", *got["model-c"])
	}
	if got["model-a"] == nil || *got["model-a"] != 6000 {
		t.Errorf("model-a: cost per success %v; want 6000 (4 runs x 3000 / 2 passes)", got["model-a"])
	}
}

func TestEvalSuitesRefusesBadDays(t *testing.T) {
	for _, q := range []string{"?days=1", "?days=abc", "?days=7&days=30"} {
		if w, body := getEvalSuites(t, t.TempDir(), q); w.Code != http.StatusBadRequest || body.OK {
			t.Errorf("%s: status %d ok %v; want 400", q, w.Code, body.OK)
		}
	}
}

// A workspace with no records (or no workspace) is an empty list, not an error.
func TestEvalSuitesNoRecords(t *testing.T) {
	for _, ws := range []string{t.TempDir(), ""} {
		w, body := getEvalSuites(t, ws, "")
		if w.Code != http.StatusOK || !body.OK || len(body.Records) != 0 || !strings.Contains(w.Body.String(), `"records":[]`) {
			t.Errorf("ws %q: status %d body %s", ws, w.Code, w.Body.String())
		}
	}
}

// The reader follows no symlink (a record folder or suite.json pointing out of
// the workspace) and skips a file over the size cap.
func TestEvalSuitesSkipsLinksAndOversize(t *testing.T) {
	ws := t.TempDir()
	started := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	good := suiteJSON(started, 1, `{"type":"bugfix","model":"model-a","runs":1,"passed":1,"pass_rate":1,"mean_cost_micro_usd":1,"cost_known":true,"mean_duration_ms":1}`, threeBugfixCases)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "suite.json"), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(ws, ".rysh", "eval-suite")
	if err := os.MkdirAll(filepath.Join(root, "2026-12-02T030000Z"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "2026-12-01T030000Z")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "suite.json"), filepath.Join(root, "2026-12-02T030000Z", "suite.json")); err != nil {
		t.Fatal(err)
	}
	writeSuite(t, ws, "2026-12-03T030000Z", good+strings.Repeat(" ", evalSuiteMaxBytes))
	writeSuite(t, ws, "2026-12-04T030000Z", good)
	w, body := getEvalSuites(t, ws, "")
	if w.Code != http.StatusOK || len(body.Records) != 1 || body.Skipped != 3 {
		t.Errorf("status %d records %d skipped %d; want 1 record, 3 skipped: %s", w.Code, len(body.Records), body.Skipped, w.Body.String())
	}
}
