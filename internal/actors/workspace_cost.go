// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/usage"
)

// handleCostCommand implements ##cost (design 003):
//
//	##cost              spend today, by pane
//	##cost week         7-day rollup, by pane
//	##cost budget <n>   set/clear this pane's token ceiling (0 clears; k/m suffix ok)
//	##cost csv [week]   write cost per pane, agent and task to <rysh dir>/reports (CF)
//	##cost history [7|30|90] [by model|workspace|day] [csv]
//	                    this machine's agent-harness usage records (design 096)
//
// It queries the session's UsageActor over the usage.inbox request/reply
// endpoint and renders the reply. Output goes to the caller's rysh buffer.
func (w *WorkspaceActor) handleCostCommand(out *strings.Builder, paneID string, args []string) {
	sub := ""
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}

	switch sub {
	case "budget":
		w.handleCostBudget(out, paneID, args[1:])
		return
	case "history":
		w.handleCostHistory(out, paneID, args[1:])
	case "csv":
		window := "today"
		if len(args) > 1 && (args[1] == "week" || args[1] == "7d") {
			window = "week"
		}
		w.exportCostCSV(out, window)
	case "", "today", "day":
		w.renderCostWindow(out, "today")
	case "week", "7d":
		w.renderCostWindow(out, "week")
	default:
		fmt.Fprintf(out, "usage: ##cost [today|week] | ##cost budget <tokens> | ##cost csv [week] | ##cost history [7|30|90] [by model|workspace|day] [csv]\n")
		w.failRyshUsage("unknown ##cost subcommand: %q", sub)
	}
}

// exportCostCSV writes the window's cost per pane, agent and task (CF).
func (w *WorkspaceActor) exportCostCSV(out *strings.Builder, window string) {
	if w.cfg.RyshDir == "" {
		fmt.Fprintf(out, "cost: no rysh directory to write the CSV to\n")
		w.failRysh("no rysh directory")
		return
	}
	reply, err := w.pub.Request(msg.UsageInboxSubject(), &msg.MsgUsageSnapshotRequest{Window: window}, 3*time.Second)
	snap, ok := reply.(*msg.MsgUsageSnapshotReply)
	if err != nil || !ok || snap == nil {
		fmt.Fprintf(out, "cost: usage ledger unavailable\n")
		w.failRysh("usage ledger unavailable")
		return
	}
	path, err := writeCostCSVFile(filepath.Join(w.cfg.RyshDir, "reports"), window, time.Now(), snap)
	if err != nil {
		fmt.Fprintf(out, "cost: writing the CSV failed: %v\n", err)
		w.failRysh("cost csv write failed")
		return
	}
	fmt.Fprintf(out, "cost %s: %d panes, %d agents, %d tasks, %s → %s\n", window, len(snap.ByPane), len(snap.ByAgent),
		len(snap.ByTask), usage.FormatUSD(snap.SessionCostMicroUSD), path)
}

// writeCostCSVFile writes reports/cost-<window>-<UTC>.csv (0600). Pure file
// I/O, so it is unit-testable.
func writeCostCSVFile(reportsDir, window string, at time.Time, snap *msg.MsgUsageSnapshotReply) (string, error) {
	if err := os.MkdirAll(reportsDir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(reportsDir, "cost-"+window+"-"+at.UTC().Format("20060102T150405Z")+".csv")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	if err := writeUsageCSV(f, snap); err != nil {
		_ = f.Close()
		return "", err
	}
	return path, f.Close()
}

func (w *WorkspaceActor) renderCostWindow(out *strings.Builder, window string) {
	reply, err := w.pub.Request(msg.UsageInboxSubject(), &msg.MsgUsageSnapshotRequest{Window: window}, 3*time.Second)
	if err != nil {
		fmt.Fprintf(out, "cost: usage ledger unavailable (%v)\n", err)
		w.failRysh("usage ledger unavailable")
		return
	}
	snap, ok := reply.(*msg.MsgUsageSnapshotReply)
	if !ok || snap == nil {
		fmt.Fprintf(out, "cost: unexpected reply from usage ledger\n")
		return
	}

	title := "Today"
	if window == "week" {
		title = "Last 7 days"
	}
	fmt.Fprintf(out, "%s · session %s\n", title, w.sessionName)

	if len(snap.ByPane) == 0 {
		fmt.Fprintf(out, "  (no spend recorded yet)\n")
		return
	}
	for _, a := range snap.ByPane {
		mark := ""
		if a.UnknownCost {
			mark = " ~"
		}
		fmt.Fprintf(out, "  pane %-10s  %8s in  %8s out  %s%s\n",
			shortID(a.Key),
			formatTokens(a.InTokens),
			formatTokens(a.OutTokens),
			usage.FormatUSD(a.CostMicroUSD),
			mark,
		)
	}
	fmt.Fprintf(out, "  %s\n", strings.Repeat("─", 46))
	fmt.Fprintf(out, "  session %-8s  %8s tok  %s\n",
		strings.ToLower(title),
		formatTokens(snap.SessionTokens),
		usage.FormatUSD(snap.SessionCostMicroUSD),
	)

	// By-agent breakdown (design 003): spend attributed to named autonomous
	// agents and humanoids. Only shown when there is any — a session with no
	// @agents/humanoids stays pane-only. Agent Keys are readable names, not UUIDs.
	if len(snap.ByAgent) > 0 {
		fmt.Fprintf(out, "  by agent:\n")
		for _, a := range snap.ByAgent {
			mark := ""
			if a.UnknownCost {
				mark = " ~"
			}
			fmt.Fprintf(out, "  @%-14s %8s in  %8s out  %s%s\n",
				truncateStr(a.Key, 14),
				formatTokens(a.InTokens),
				formatTokens(a.OutTokens),
				usage.FormatUSD(a.CostMicroUSD),
				mark,
			)
		}
	}

	writeCeilingLines(out, snap.Ceilings)
}

// writeCeilingLines lists each pane's token and estimated-cost ceilings.
func writeCeilingLines(out *strings.Builder, ceilings []msg.UsageCeiling) {
	for _, c := range ceilings {
		if c.CeilingTokens > 0 {
			fmt.Fprintf(out, "  budget pane %-10s %s / %s (%d%%)\n",
				shortID(c.PaneID), formatTokens(c.SpentTokens), formatTokens(c.CeilingTokens),
				int(c.SpentTokens*100/c.CeilingTokens))
		}
		if c.CeilingMicroUSD > 0 {
			fmt.Fprintf(out, "  budget pane %-10s %s / %s (%d%%) estimated, today\n",
				shortID(c.PaneID), usage.FormatUSD(c.SpentMicroUSD), usage.FormatUSD(c.CeilingMicroUSD),
				int(c.SpentMicroUSD*100/c.CeilingMicroUSD))
		}
	}
}

// usdBudgetMax bounds a typed dollar ceiling ($1,000,000 a day).
const usdBudgetMax = 1_000_000 * 1_000_000

// parseUSDBudget reads "$5", "$0.50" or "$0" (clear) as micro-USD. ok is false
// when s is not a dollar amount at all (then it is a token count).
func parseUSDBudget(s string) (micro int64, ok bool, err error) {
	if !strings.HasPrefix(s, "$") {
		return 0, false, nil
	}
	num := strings.TrimPrefix(s, "$")
	whole, frac, _ := strings.Cut(num, ".")
	if whole == "" || len(frac) > 6 || strings.Trim(whole, "0123456789") != "" || strings.Trim(frac, "0123456789") != "" {
		return 0, true, fmt.Errorf("%q is not a dollar amount like $5 or $0.50", s)
	}
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || w > usdBudgetMax/1_000_000 {
		return 0, true, fmt.Errorf("%q is too large", s)
	}
	f := int64(0)
	if frac != "" {
		f, _ = strconv.ParseInt(frac+strings.Repeat("0", 6-len(frac)), 10, 64)
	}
	return w*1_000_000 + f, true, nil
}

func (w *WorkspaceActor) handleCostBudget(out *strings.Builder, paneID string, args []string) {
	if len(args) == 0 {
		fmt.Fprintf(out, "usage: ##cost budget <tokens> | $<amount>   (0 / $0 clears; k/m suffix ok, e.g. 500k; $5 is a daily estimated-cost ceiling)\n")
		return
	}
	if micro, ok, err := parseUSDBudget(args[0]); ok {
		if err != nil {
			fmt.Fprintf(out, "cost: %v\n", err)
			w.failRysh("cost: %v", err)
			return
		}
		if err := w.pub.Send(msg.UsageInboxSubject(), &msg.MsgUsageBudgetSet{PaneID: paneID, USD: true, CeilingMicroUSD: micro}); err != nil {
			fmt.Fprintf(out, "cost: failed to set budget: %v\n", err)
			w.failRysh("cost: failed to set budget: %v", err)
			return
		}
		if micro == 0 {
			fmt.Fprintf(out, "cost: estimated-cost budget cleared for pane %s\n", shortID(paneID))
		} else {
			fmt.Fprintf(out, "cost: daily estimated-cost budget set to %s for pane %s (rysh's price-table estimate)\n", usage.FormatUSD(micro), shortID(paneID))
		}
		return
	}
	n, err := parseTokenCount(args[0])
	if err != nil {
		fmt.Fprintf(out, "cost: invalid token count %q: %v\n", args[0], err)
		w.failRysh("cost: invalid token count %q: %v", args[0], err)
		return
	}
	if err := w.pub.Send(msg.UsageInboxSubject(), &msg.MsgUsageBudgetSet{PaneID: paneID, CeilingTokens: n}); err != nil {
		fmt.Fprintf(out, "cost: failed to set budget: %v\n", err)
		w.failRysh("cost: failed to set budget: %v", err)
		return
	}
	if n == 0 {
		fmt.Fprintf(out, "cost: budget cleared for pane %s\n", shortID(paneID))
	} else {
		fmt.Fprintf(out, "cost: budget set to %s tokens for pane %s\n", formatTokens(n), shortID(paneID))
	}
}

// ---------------------------------------------------------------------------
// Formatting helpers (shortID lives in upstream_share.go)
// ---------------------------------------------------------------------------

// formatTokens renders a token count compactly (e.g. 412k, 2.9M).
func formatTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return strconv.FormatFloat(float64(n)/1_000_000, 'f', 1, 64) + "M"
	case n >= 1_000:
		return strconv.FormatInt(n/1_000, 10) + "k"
	default:
		return strconv.FormatInt(n, 10)
	}
}

// parseTokenCount parses "500k", "2m", "100000" into a token count.
func parseTokenCount(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	mult := int64(1)
	switch s[len(s)-1] {
	case 'k':
		mult, s = 1_000, s[:len(s)-1]
	case 'm':
		mult, s = 1_000_000, s[:len(s)-1]
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, err
	}
	if f < 0 {
		return 0, fmt.Errorf("negative")
	}
	return int64(f * float64(mult)), nil
}
