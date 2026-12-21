// SPDX-License-Identifier: Apache-2.0

package msg

// Spend alerts (SPEND-ALERT, sprint 0.2.26): the usage ledger says once per
// UTC day when a pane's or a customer's spend first reaches a level (75, 90
// and 100 % of its ceiling by default). Session-local: it travels on this
// daemon's bus only, to the needs-you notifier, never upstream.

const TagUsageSpendAlert = "MsgUsageSpendAlert"

// MsgUsageSpendAlert is one crossing. Scope is UsageScopePane (the token
// ceiling), UsageScopePaneUSD (the estimated-cost ceiling, micro-USD) or
// UsageScopeTenant (Tenant's token ceiling); Level is the highest level the
// call reached, so a jump past two levels is one alert.
type MsgUsageSpendAlert struct {
	Day     string `json:"day"`
	PaneID  string `json:"pane_id"`
	Scope   string `json:"scope"`
	Tenant  string `json:"tenant,omitempty"`
	Level   int    `json:"level"`
	Spent   int64  `json:"spent"`
	Ceiling int64  `json:"ceiling"`
}

// UsageSpendAlertSubject is the exact subject spend alerts are published on.
func UsageSpendAlertSubject() string { return T("usage", "spendAlert") }
