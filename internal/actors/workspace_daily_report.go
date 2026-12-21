// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/rysh-ai/rysh-cli-code/internal/usage"
)

// ---------------------------------------------------------------------------
// Daily report (MORNING-REPORT, sprint 0.2.27 row in the merged 0.2.30 plan):
// a digest of what the agents did overnight, written to
// reports/daily-<date>.md beside the weekly usage digest. Counts and names
// only, never screen text (design 074 rule): a recipe, a pane name, a repo and
// PR number, a tool name. The free-text fields below come from the sources as
// they are and are never printed.
// ---------------------------------------------------------------------------

// dailyReportInput is what the daemon gathers for one report window.
type dailyReportInput struct {
	Date         string    // local date of the morning, e.g. "2026-12-06"
	Since, Until time.Time // the window: runs that ended in it count
	Runs         []dailyRun
	PRs          []dailyPR
	CostMicroUSD int64
	Tokens       int64
	CostUnknown  bool   // the usage ledger did not answer
	CostWindow   string // what the cost covers, when it is not the window
	Approvals    []dailyApproval
}

// dailyRun is one automation run (run-history.jsonl).
type dailyRun struct {
	Recipe string
	Kind   string
	Ended  time.Time
	OK     bool
	Cause  string // free text from the run; never printed
}

// dailyPR is one pull request a pane's review watched.
type dailyPR struct {
	Repo   string // owner/name
	Number int
	State  string // open | merged | closed
	Red    bool   // a failed check on its head
	Title  string // free text from the forge; never printed
}

// dailyApproval is one approval still waiting.
type dailyApproval struct {
	Pane    string
	Tool    string
	Since   time.Time
	Command string // what the agent asked to run; never printed
}

// renderDailyReport builds the markdown for in, with the sections runs, prs,
// failures, cost and approvals.
func renderDailyReport(in dailyReportInput) string {
	var runs []dailyRun
	ok := 0
	for _, r := range in.Runs {
		if r.Ended.Before(in.Since) || r.Ended.After(in.Until) {
			continue
		}
		runs = append(runs, r)
		if r.OK {
			ok++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# rysh daily report — %s\n\n", dailyName(in.Date))
	fmt.Fprintf(&b, "Window: %s to %s UTC\n", dailyTime(in.Since), dailyTime(in.Until))

	b.WriteString("\n## runs\n\n")
	fmt.Fprintf(&b, "%d run(s): %d ok, %d failed\n", len(runs), ok, len(runs)-ok)
	for _, r := range runs {
		fmt.Fprintf(&b, "- %s (%s) %s, ended %s\n", dailyName(r.Recipe), dailyName(r.Kind), dailyResult(r.OK), dailyTime(r.Ended))
	}

	b.WriteString("\n## prs\n\n")
	if len(in.PRs) == 0 {
		b.WriteString("none\n")
	}
	for _, p := range in.PRs {
		red := ""
		if p.Red {
			red = ", check red"
		}
		fmt.Fprintf(&b, "- %s %s%s\n", dailyPRName(p), dailyName(p.State), red)
	}

	b.WriteString("\n## failures\n\n")
	n := 0
	for _, r := range runs {
		if !r.OK {
			fmt.Fprintf(&b, "- run %s\n", dailyName(r.Recipe))
			n++
		}
	}
	for _, p := range in.PRs {
		if p.Red {
			fmt.Fprintf(&b, "- PR %s\n", dailyPRName(p))
			n++
		}
	}
	if n == 0 {
		b.WriteString("none\n")
	}

	b.WriteString("\n## cost\n\n")
	switch {
	case in.CostUnknown:
		b.WriteString("unknown (the usage ledger did not answer)\n")
	case in.CostWindow != "":
		fmt.Fprintf(&b, "%s over %s tokens, %s\n", usage.FormatUSD(in.CostMicroUSD), formatTokens(in.Tokens), in.CostWindow)
	default:
		fmt.Fprintf(&b, "%s over %s tokens\n", usage.FormatUSD(in.CostMicroUSD), formatTokens(in.Tokens))
	}

	b.WriteString("\n## approvals\n\n")
	fmt.Fprintf(&b, "%d waiting\n", len(in.Approvals))
	for _, a := range in.Approvals {
		fmt.Fprintf(&b, "- %s: %s, since %s\n", dailyName(a.Pane), dailyName(a.Tool), dailyTime(a.Since))
	}
	return b.String()
}

func dailyResult(ok bool) string {
	if ok {
		return "ok"
	}
	return "failed"
}

func dailyTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") }

func dailyPRName(p dailyPR) string { return fmt.Sprintf("%s#%d", dailyName(p.Repo), p.Number) }

// dailyName prints a name from a source on one line: control and format
// characters (bidi overrides among them) and line or paragraph separators
// become spaces, so a name can never start a line (or a "## " section) of its
// own or reorder the text around it, and it is cut at 64 runes.
func dailyName(s string) string {
	r := []rune(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || unicode.In(c, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return c
	}, s))
	if len(r) > 64 {
		r = append(r[:63], '…')
	}
	return string(r)
}

// writeDailyReport writes reports/daily-<date>.md and returns its path.
// The date must be a plain YYYY-MM-DD, so the file name stays in reportsDir.
func writeDailyReport(reportsDir string, in dailyReportInput) (string, error) {
	if d, err := time.Parse("2006-01-02", in.Date); err != nil || d.Format("2006-01-02") != in.Date {
		return "", errors.New("daily report: bad date")
	}
	name := "daily-" + in.Date + ".md"
	if err := writeReportFile(reportsDir, name, []byte(renderDailyReport(in))); err != nil {
		return "", err
	}
	return filepath.Join(reportsDir, name), nil
}
