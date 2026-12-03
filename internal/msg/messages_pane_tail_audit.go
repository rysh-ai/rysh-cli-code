// SPDX-License-Identifier: Apache-2.0

package msg

import "time"

// TagPaneTailAudit tags a pane_tail audit record (N3a, security-lead ledger
// 242) in its durable stream.
const TagPaneTailAudit = "pane_tail_audit"

// MsgPaneTailAudit is one pane_tail relay as the durable audit stores it:
// metadata only, never pane content.
type MsgPaneTailAudit struct {
	Humanoid  string    `json:"humanoid"`
	Channel   string    `json:"channel"`
	PaneID    string    `json:"pane_id"`
	Lines     int       `json:"lines"`
	Bytes     int       `json:"bytes"`
	Redacted  int       `json:"redacted"`
	Withheld  int       `json:"withheld"`
	Truncated bool      `json:"truncated"`
	Time      time.Time `json:"time"`
}
