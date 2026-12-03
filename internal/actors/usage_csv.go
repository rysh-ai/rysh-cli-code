// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CF (R19): the cost snapshot as CSV, one row per pane, agent, task and task
// seat and a total row. Counts and costs only: keys are pane names/ids, agent
// kinds and task labels, never content.
//
//   - list_cost_usd is the calls priced at the pricing table's list prices
//     (internal/usage), µUSD written with six decimals by integer arithmetic.
//     It is not what was paid: a Claude subscription, for one, is a flat fee
//     (cost-management R2).
//   - in_total is true for pane rows only: the agent, task and seat views
//     re-count the same calls, so a spreadsheet sums in_total rows (R1).

var usageCSVHeader = []string{"view", "key", "in_total", "calls", "in_tokens", "out_tokens", "cache_read", "cache_write", "list_cost_usd", "unknown_cost"}

// usdString renders µUSD as dollars with six decimals, exactly.
func usdString(micro int64) string {
	sign := ""
	if micro < 0 {
		sign, micro = "-", -micro
	}
	return fmt.Sprintf("%s%d.%06d", sign, micro/1_000_000, micro%1_000_000)
}

// csvCell keeps a spreadsheet from reading user text as a formula.
func csvCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func writeUsageCSV(w io.Writer, snap *msg.MsgUsageSnapshotReply) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(usageCSVHeader); err != nil {
		return err
	}
	row := func(view string, a msg.UsageAgg) []string {
		return []string{view, csvCell(a.Key), strconv.FormatBool(view == "pane"), strconv.FormatInt(a.Calls, 10), strconv.FormatInt(a.InTokens, 10),
			strconv.FormatInt(a.OutTokens, 10), strconv.FormatInt(a.CacheRead, 10), strconv.FormatInt(a.CacheWrite, 10),
			usdString(a.CostMicroUSD), strconv.FormatBool(a.UnknownCost)}
	}
	var total msg.UsageAgg
	for _, v := range []struct {
		name string
		aggs []msg.UsageAgg
	}{{"pane", snap.ByPane}, {"agent", snap.ByAgent}, {"task", snap.ByTask}, {"task_seat", snap.ByTaskSeat}} {
		for _, a := range v.aggs {
			if err := cw.Write(row(v.name, a)); err != nil {
				return err
			}
			if v.name == "pane" { // the total is by pane only, like the ledger's
				total.Calls += a.Calls
				total.InTokens += a.InTokens
				total.OutTokens += a.OutTokens
				total.CacheRead += a.CacheRead
				total.CacheWrite += a.CacheWrite
				total.UnknownCost = total.UnknownCost || a.UnknownCost
			}
		}
	}
	total.Key, total.CostMicroUSD = snap.Window, snap.SessionCostMicroUSD
	if err := cw.Write(row("total", total)); err != nil {
		return err
	}
	cw.Flush()
	return cw.Error()
}
