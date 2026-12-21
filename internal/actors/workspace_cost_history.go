// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	sharedmsg "github.com/rysh-ai/rysh-cli-shared/msg"

	"github.com/rysh-ai/rysh-cli-code/internal/gateway"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/usage"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// ##cost history (design 096 H-4): this machine's own agent-harness usage
// records (Claude Code, Codex) by model, workspace or day. A scan reads
// transcript files and takes seconds, so it runs off the workspace mailbox
// and posts its result to the calling pane.

// Seams for tests.
var (
	usageHistoryOptions = usagehist.DefaultOptions
	readUsageHistory    = usagehist.Read
	readLedgerDays      = requestLedgerDays
	readBudgets         = requestBudgets
)

// requestBudgets asks the usage ledger for today's per-pane ceilings (T3-6b).
// No answer means no budgets section; the history itself is unaffected.
func requestBudgets(pub *msg.NATSPublisher) []msg.UsageCeiling {
	if pub == nil {
		return nil
	}
	reply, err := pub.Request(msg.UsageInboxSubject(), &msg.MsgUsageSnapshotRequest{Window: "today"}, 3*time.Second)
	if err != nil {
		return nil
	}
	snap, ok := reply.(*msg.MsgUsageSnapshotReply)
	if !ok || snap == nil {
		return nil
	}
	return snap.Ceilings
}

// budgetLines is the budgets section under the history: each pane's use
// against its daily ceiling, and STOPPED once the proxy refuses it (design
// 001 section 4.4, a dialect 429 at the ceiling). "" when no pane has one.
func budgetLines(ceilings []msg.UsageCeiling) string {
	var b strings.Builder
	for _, c := range ceilings {
		if c.CeilingTokens > 0 {
			fmt.Fprintf(&b, "  pane %-10s %s / %s tokens (%d%%)%s\n",
				shortID(c.PaneID), formatTokens(c.SpentTokens), formatTokens(c.CeilingTokens),
				int(c.SpentTokens*100/c.CeilingTokens), stoppedMark(c.SpentTokens >= c.CeilingTokens))
		}
		if c.CeilingMicroUSD > 0 {
			fmt.Fprintf(&b, "  pane %-10s %s / %s estimated (%d%%)%s\n",
				shortID(c.PaneID), usage.FormatUSD(c.SpentMicroUSD), usage.FormatUSD(c.CeilingMicroUSD),
				int(c.SpentMicroUSD*100/c.CeilingMicroUSD), stoppedMark(c.SpentMicroUSD >= c.CeilingMicroUSD))
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "budgets today (the proxy stops a pane at its ceiling; set one with ##cost budget):\n" + b.String()
}

func stoppedMark(over bool) string {
	if over {
		return "  STOPPED"
	}
	return ""
}

// requestLedgerDays asks this session's usage ledger for its days by source
// and harness (design 096 H-3). No answer means no ledger rows: the history
// then shows the harness rows alone.
func requestLedgerDays(pub *msg.NATSPublisher, days int) []usagehist.LedgerDay {
	if pub == nil {
		return nil
	}
	reply, err := pub.Request(msg.UsageInboxSubject(), &msg.MsgUsageLedgerDaysRequest{Days: days}, 3*time.Second)
	if err != nil {
		return nil
	}
	r, ok := reply.(*msg.MsgUsageLedgerDaysReply)
	if !ok {
		return nil
	}
	out := make([]usagehist.LedgerDay, 0, len(r.Rows))
	for _, l := range r.Rows {
		out = append(out, usagehist.LedgerDay{
			Day: l.Day, Source: l.Source, Harness: l.Harness,
			In: l.In, Out: l.Out, CacheRead: l.CacheRead, CacheWrite: l.CacheWrite,
			Calls: l.Calls, CostMicroUSD: l.CostMicroUSD, CostKnown: l.CostKnown,
		})
	}
	return out
}

// sessionWorkspace is the workspace root this session runs in (the parent of
// its .rysh directory): the workspace of its ledger rows.
func (w *WorkspaceActor) sessionWorkspace() string {
	if w.cfg.RyshDir == "" {
		return ""
	}
	return filepath.Dir(w.cfg.RyshDir)
}

const costHistoryUsage = "usage: ##cost history [24h|7|30|90] [by model|workspace|day] [csv]"

// parseCostHistoryArgs reads `[24h|7|30|90] [by model|workspace|day] [csv]`;
// 24h is the rolling last 24 hours (hours = 24).
func parseCostHistoryArgs(args []string) (days, hours int, by string, csv bool, err error) {
	days, by = 30, "model"
	for i := 0; i < len(args); i++ {
		switch a := strings.ToLower(strings.TrimSpace(args[i])); a {
		case "7", "30", "90":
			days, _ = strconv.Atoi(a)
			hours = 0
		case "24h":
			days, hours = 1, 24
		case "csv":
			csv = true
		case "by":
			if i+1 >= len(args) {
				return 0, 0, "", false, errors.New("by needs model, workspace or day")
			}
			i++
			switch v := strings.ToLower(args[i]); v {
			case "model", "workspace", "day":
				by = v
			default:
				return 0, 0, "", false, fmt.Errorf("by %q: want model, workspace or day", v)
			}
		default:
			return 0, 0, "", false, fmt.Errorf("unknown argument %q", a)
		}
	}
	return days, hours, by, csv, nil
}

func (w *WorkspaceActor) handleCostHistory(out *strings.Builder, paneID string, args []string) {
	days, hours, by, csv, err := parseCostHistoryArgs(args)
	if err != nil {
		fmt.Fprintln(out, costHistoryUsage)
		w.failRyshUsage("##cost history: %v", err)
		return
	}
	reports := ""
	if csv {
		if w.cfg.RyshDir == "" {
			fmt.Fprintf(out, "cost history: no rysh directory to write the CSV to\n")
			w.failRysh("no rysh directory")
			return
		}
		reports = filepath.Join(w.cfg.RyshDir, "reports")
	}
	window := fmt.Sprintf("%d days", days)
	if hours > 0 {
		window = "the last 24 hours"
	}
	fmt.Fprintf(out, "cost history: reading this machine's usage records for %s in the background; the result follows in this pane\n", window)
	pub, opts, workspace := w.pub, usageHistoryOptions(), w.sessionWorkspace()
	opts.Days, opts.Hours = days, hours
	if hours > 0 {
		days = 2 // the ledger keeps whole UTC days: today and yesterday cover 24 h
	}
	go func() {
		ledger := readLedgerDays(pub, days)
		text := costHistoryResult(opts, by, reports, ledger, workspace, time.Now())
		if reports == "" {
			text += budgetLines(readBudgets(pub))
		}
		_ = pub.SendPaneRyshOutput(paneID, text)
	}()
}

// costHistoryResult is the text the pane gets: the table, or where the CSV
// went (reports != ""), or why neither. The ledger rows join the harness rows
// without double counting (usagehist.Join).
func costHistoryResult(opts usagehist.Options, by, reports string, ledger []usagehist.LedgerDay, workspace string, now time.Time) string {
	scan, err := readUsageHistory(opts)
	if err != nil {
		return fmt.Sprintf("cost history: reading the usage records failed: %v\n", err)
	}
	scan = usagehist.Join(scan, ledger, workspace)
	if reports != "" {
		if err := os.MkdirAll(reports, 0o755); err != nil {
			return fmt.Sprintf("cost history: %v\n", err)
		}
		span := fmt.Sprintf("%dd", opts.Days)
		if opts.Hours > 0 {
			span = fmt.Sprintf("%dh", opts.Hours)
		}
		path := filepath.Join(reports, fmt.Sprintf("usage-history-%s-%s.csv", span, now.UTC().Format("20060102T150405Z")))
		if err := usagehist.WriteCSVFile(path, scan.Rows); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return fmt.Sprintf("cost history: %s exists and is never overwritten; run it again in a second\n", path)
			}
			return fmt.Sprintf("cost history: writing the CSV failed: %v\n", err)
		}
		return fmt.Sprintf("cost history %s to %s: %d rows (list-price equivalent, reported by your machine) → %s\n", scan.From, scan.To, len(scan.Rows), path)
	}
	var b strings.Builder
	if err := usagehist.WriteTable(&b, scan, by); err != nil {
		return fmt.Sprintf("cost history: %v\n", err)
	}
	return b.String()
}

// usageHistoryFeed gives the T-1 upload rows for the last n days: the
// harness records joined with the ledger (no double counting), then reduced
// to day totals per harness and model (gateway.ModelDaysFrom drops the
// workspace and the proxy cross-check). A scan that fails sends nothing.
// limits gives the limit readings of the last scan days made (T3-6), so one
// read of the records serves both.
func usageHistoryFeed(pub *msg.NATSPublisher, workspace string) (days func(int) []sharedmsg.GatewayModelDay, limits func() []sharedmsg.GatewayLimitReading, activity func(int) []sharedmsg.GatewayActivityDay) {
	var mu sync.Mutex
	var last []sharedmsg.GatewayLimitReading
	var lastActivity []sharedmsg.GatewayActivityDay
	days = func(n int) []sharedmsg.GatewayModelDay {
		opts := usageHistoryOptions()
		opts.Days = n
		scan, err := readUsageHistory(opts)
		mu.Lock()
		last, lastActivity = nil, nil
		if err == nil {
			for _, a := range scan.Activity {
				lastActivity = append(lastActivity, sharedmsg.GatewayActivityDay{Date: a.Day, ActiveSeconds: a.Seconds})
			}
			for _, l := range scan.Limits {
				last = append(last, sharedmsg.GatewayLimitReading{Harness: sharedmsg.ModelDayLabel(l.Harness), Window: sharedmsg.ModelDayLabel(l.Window),
					WindowMinutes: l.WindowMinutes, UsedPercent: l.UsedPercent, ResetsAt: l.ResetsAt, ObservedAt: l.ObservedAt})
			}
		}
		mu.Unlock()
		if err != nil {
			return nil
		}
		return gateway.ModelDaysFrom(usagehist.Join(scan, readLedgerDays(pub, n), workspace))
	}
	limits = func() []sharedmsg.GatewayLimitReading {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
	// TEAM-INSIGHTS: agent-active seconds per day from the same scan, after
	// days like the limits (the ledger calls it right after days).
	activity = func(int) []sharedmsg.GatewayActivityDay {
		mu.Lock()
		defer mu.Unlock()
		return lastActivity
	}
	return days, limits, activity
}

// usageMachineKey is this machine's key in the upstream workspace (T3-6),
// from the secret in ~/.rysh; "" when it cannot be made (no key is sent).
var usageMachineKey = func(workspace string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || workspace == "" {
		return ""
	}
	k, err := gateway.MachineKey(filepath.Join(home, ".rysh"), workspace)
	if err != nil {
		slog.Debug("gateway: no machine key, history uploads without one", "err", err)
		return ""
	}
	return k
}
