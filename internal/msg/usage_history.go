// SPDX-License-Identifier: Apache-2.0

package msg

import "encoding/json"

// Usage history (design 096 H-3): the usage ledger's days by source and
// harness, asked for by ##cost history and the history upload. Session-local:
// it travels on this daemon's bus only, never upstream.

const (
	TagUsageLedgerDaysRequest = "MsgUsageLedgerDaysRequest"
	TagUsageLedgerDaysReply   = "MsgUsageLedgerDaysReply"
)

// MsgUsageLedgerDaysRequest asks the usage actor for the last Days UTC days.
type MsgUsageLedgerDaysRequest struct {
	Days int `json:"days"`
}

// UsageLedgerDay is one day of the ledger for one source and harness.
type UsageLedgerDay struct {
	Day          string `json:"day"`
	Source       string `json:"source"`
	Harness      string `json:"harness"`
	In           int64  `json:"in_tokens"`
	Out          int64  `json:"out_tokens"`
	CacheRead    int64  `json:"cache_read"`
	CacheWrite   int64  `json:"cache_write"`
	Calls        int64  `json:"calls"`
	CostMicroUSD int64  `json:"cost_micro_usd"`
	CostKnown    bool   `json:"cost_known"`
}

// MsgUsageLedgerDaysReply carries the days, oldest first.
type MsgUsageLedgerDaysReply struct {
	Rows []UsageLedgerDay `json:"rows"`
}

// Usage history for the web and phone views (design 096 H-4): the harness
// records joined with the ledger, as ##cost history reads them, asked for by
// the web server on this daemon's bus. Workspaces and skipped files leave the
// daemon as their last path element only (T-1: full paths stay on the CLI,
// the pane and the desktop window).
const (
	TagUsageHistoryRequest = "MsgUsageHistoryRequest"
	TagUsageHistoryReply   = "MsgUsageHistoryReply"
)

// MsgUsageHistoryRequest asks the workspace for the last Days UTC days (7, 30
// or 90), or, with Hours 24, the rolling last 24 hours (T3-6).
type MsgUsageHistoryRequest struct {
	Days  int `json:"days"`
	Hours int `json:"hours,omitempty"`
}

// MsgUsageHistoryReply carries the scan (usagehist.Scan JSON), or Error.
type MsgUsageHistoryReply struct {
	Error string          `json:"error,omitempty"`
	Scan  json.RawMessage `json:"scan,omitempty"`
}
