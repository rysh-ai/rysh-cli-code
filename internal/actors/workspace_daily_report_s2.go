// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"time"
)

// ---------------------------------------------------------------------------
// MORNING-REPORT step 2: the runs come from run-history.jsonl, the report is
// written once a day after notify.daily_report.at (a .last-daily marker in the
// reports dir), and ##report daily --now writes one at once. The needs-you
// notifier reads the marker and tells its sinks (notify.daily_report.send).
// ---------------------------------------------------------------------------

// dailyHistoryTail bounds how much of run-history.jsonl is read: its end.
const dailyHistoryTail = 4 << 20

// dailyCheckEvery bounds how often the status refresh looks at the clock.
const dailyCheckEvery = time.Minute

// readDailyRuns returns the runs in historyPath that ended in [since, until],
// in file order. A missing file, a bad line or a bad time is skipped.
func readDailyRuns(historyPath string, since, until time.Time) []dailyRun {
	f, err := openRegularNoFollow(historyPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > dailyHistoryTail {
		if _, err := f.Seek(fi.Size()-dailyHistoryTail, io.SeekStart); err != nil {
			return nil
		}
	}
	var runs []dailyRun
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var rec runHistoryRecord
		if json.Unmarshal(sc.Bytes(), &rec) != nil { // also the cut first line of a tail
			continue
		}
		ended, err := time.Parse(time.RFC3339, rec.Ended)
		if err != nil || ended.Before(since) || ended.After(until) {
			continue
		}
		runs = append(runs, dailyRun{Recipe: rec.Recipe, Kind: rec.Kind, Ended: ended,
			OK: rec.Cause == "fulfilled" || rec.Cause == "done", Cause: rec.Cause})
	}
	return runs
}

// dailyReportWindow is the report of now's local day: due from at (time past
// local midnight) on, covering the 24 hours before then.
func dailyReportWindow(now time.Time, at time.Duration) (date string, since, until time.Time, due bool) {
	y, m, d := now.Date()
	until = time.Date(y, m, d, 0, 0, 0, 0, now.Location()).Add(at)
	return now.Format("2006-01-02"), until.Add(-24 * time.Hour), until, !now.Before(until)
}

// lastDailyReport is the date in the reports dir's .last-daily marker, or "".
func lastDailyReport(reportsDir string) string {
	return readReportMarker(filepath.Join(reportsDir, ".last-daily"))
}

// writeDailyReportOnce writes reports/daily-<date>.md and the .last-daily
// marker, unless the marker already names in.Date (wrote=false then).
func writeDailyReportOnce(reportsDir string, in dailyReportInput) (path string, wrote bool, err error) {
	if lastDailyReport(reportsDir) == in.Date {
		return "", false, nil
	}
	path, err = writeDailyReport(reportsDir, in)
	if err != nil {
		return "", false, err
	}
	if err := writeReportFile(reportsDir, ".last-daily", []byte(in.Date+"\n")); err != nil {
		return path, true, err
	}
	return path, true, nil
}

// gatherDailyReport fills the report input for [since, until]: the runs from
// this workspace's run history and the cost of the two UTC days the window
// touches (the usage ledger keeps days).
func (w *WorkspaceActor) gatherDailyReport(date string, since, until time.Time) dailyReportInput {
	in := dailyReportInput{Date: date, Since: since, Until: until,
		Runs: readDailyRuns(filepath.Join(w.browserWorkDir(), ".rysh", "automations", "run-history.jsonl"), since, until)}
	if reply := w.queryUsage("2d"); reply != nil {
		in.CostMicroUSD, in.Tokens, in.CostWindow = reply.SessionCostMicroUSD, reply.SessionTokens, "yesterday and today (UTC days)"
	} else {
		in.CostUnknown = true
	}
	return in
}

// maybeWriteDailyReport writes the day's report once it is due (status
// refresh). The notifier sends "it is ready" from the marker.
func (w *WorkspaceActor) maybeWriteDailyReport() {
	d := w.cfg.NotifyDailyReport
	if !d.Enabled() || w.cfg.RyshDir == "" || time.Since(w.dailyCheckedAt) < dailyCheckEvery {
		return
	}
	w.dailyCheckedAt = time.Now()
	date, since, until, due := dailyReportWindow(time.Now(), d.At)
	reportsDir := filepath.Join(w.cfg.RyshDir, "reports")
	if !due || lastDailyReport(reportsDir) == date {
		return
	}
	path, wrote, err := writeDailyReportOnce(reportsDir, w.gatherDailyReport(date, since, until))
	if err != nil || !wrote || w.activePaneID == "" {
		return
	}
	_ = w.pub.SendPaneRyshOutput(w.activePaneID, fmt.Sprintf("[report] daily report for %s → %s\n", date, path))
}

// handleReportCommand is ##report.
func (w *WorkspaceActor) handleReportCommand(out io.Writer, paneID string, args []string) {
	if len(args) == 0 || args[0] != "daily" {
		ryshWriter(out).Usage(
			"##report daily          when the daily report is written, and the last one",
			"##report daily --now    write a report of the last 24 hours now (the daily one still comes)")
		w.failRyshUsage("usage: ##report daily [--now]")
		return
	}
	if w.cfg.RyshDir == "" {
		fmt.Fprint(out, "\n[rysh] no rysh dir: no report\n")
		w.failRysh("no rysh dir")
		return
	}
	reportsDir := filepath.Join(w.cfg.RyshDir, "reports")
	if len(args) > 1 && args[1] == "--now" {
		now := time.Now()
		path, err := writeDailyReport(reportsDir, w.gatherDailyReport(now.Format("2006-01-02"), now.Add(-24*time.Hour), now))
		if err != nil {
			fmt.Fprintf(out, "\n[rysh] daily report: %v\n", err)
			w.failRysh("daily report: %v", err)
			return
		}
		fmt.Fprintf(out, "\n[rysh] daily report → %s\n", path)
		return
	}
	d := w.cfg.NotifyDailyReport
	state := "off (set notify.daily_report.at in rysh.config.yaml)"
	if d.Enabled() {
		state = fmt.Sprintf("every day at %02d:%02d local", int(d.At.Hours()), int(d.At.Minutes())%60)
		if d.Send {
			state += ", and the needs_you sinks are told"
		}
	}
	last := lastDailyReport(reportsDir)
	if last == "" {
		last = "none yet"
	}
	fmt.Fprintf(out, "\n[rysh] daily report: %s; last: %s\n", state, dailyName(last))
}
