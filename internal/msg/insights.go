// SPDX-License-Identifier: Apache-2.0

package msg

import "encoding/json"

// TEAM-INSIGHTS manager page (rysh-cli-app, sprint 0.2.30 row C): the web
// server asks the workspace for the upstream GET
// /api/workspaces/<ws>/insights?weeks=N. The daemon's usage ledger makes that
// call with its key, so the key never reaches the web server or the page.
const (
	TagInsightsRequest = "MsgInsightsRequest"
	TagInsightsReply   = "MsgInsightsReply"
)

// MsgInsightsRequest asks for the last Weeks weeks (1..12).
type MsgInsightsRequest struct {
	Weeks int `json:"weeks"`
}

// MsgInsightsReply carries the upstream status and JSON body unchanged. With
// no upstream call made, NoUpstream (governance off or not configured) or
// Error (unreachable, a redirect, a body too large) says why.
type MsgInsightsReply struct {
	Status     int             `json:"status,omitempty"`
	Body       json.RawMessage `json:"body,omitempty"`
	NoUpstream bool            `json:"no_upstream,omitempty"`
	Error      string          `json:"error,omitempty"`
}
