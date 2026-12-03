// SPDX-License-Identifier: Apache-2.0

package usagehist

import "sort"

// LedgerModel is the model column of a row from rysh's own usage ledger: the
// ledger keeps no model as a dimension (design 096 H-3).
const LedgerModel = "(ledger)"

// LedgerDay is one UTC day of rysh's usage ledger for one source (agent, eval,
// proxy, ci) and harness (the pane's agent, a named rysh agent, or the CLI
// behind the proxy).
type LedgerDay struct {
	Day          string `json:"day"`
	Source       string `json:"source"`
	Harness      string `json:"harness"`
	In           int64  `json:"in_tokens"`
	Out          int64  `json:"out_tokens"`
	CacheRead    int64  `json:"cache_read"`
	CacheWrite   int64  `json:"cache_write"`
	Calls        int64  `json:"calls"`
	CostMicroUSD int64  `json:"list_cost_micro_usd"`
	CostKnown    bool   `json:"cost_known"`
}

// harnessCounted names the harnesses whose own records Read always looks
// for. A proxy row from one of their panes is the same reply seen a second
// time; so is one from any other harness the scan names as read (OpenCode).
var harnessCounted = map[string]bool{"claude": true, "codex": true}

// Join adds the ledger to a scan without double counting (design 096 H-3):
// rysh's own seats and other CLIs' proxy rows join the rows as model
// LedgerModel under workspace; the proxy rows of claude and codex panes go to
// ProxySaw, a cross-check only. Days outside the scan's window are left out.
func Join(s Scan, ledger []LedgerDay, workspace string) Scan {
	counted := map[string]bool{}
	for h := range harnessCounted {
		counted[h] = true
	}
	for _, h := range s.Harnesses {
		counted[h] = true
	}
	for _, l := range ledger {
		if l.Day < s.From || l.Day > s.To {
			continue
		}
		row := Row{
			Day: l.Day, Harness: l.Harness, Model: LedgerModel, Workspace: workspace,
			In: l.In, Out: l.Out, CacheRead: l.CacheRead, CacheWrite: l.CacheWrite,
			Replies: l.Calls, CostMicroUSD: l.CostMicroUSD, CostKnown: l.CostKnown,
		}
		if l.Source == "proxy" && counted[l.Harness] {
			s.ProxySaw = append(s.ProxySaw, row)
			continue
		}
		s.Rows = append(s.Rows, row)
	}
	sort.SliceStable(s.Rows, func(i, j int) bool {
		if s.Rows[i].Day != s.Rows[j].Day {
			return s.Rows[i].Day < s.Rows[j].Day
		}
		return s.Rows[i].key() < s.Rows[j].key()
	})
	return s
}
