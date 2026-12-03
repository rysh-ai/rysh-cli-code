// SPDX-License-Identifier: Apache-2.0

package msg

import "encoding/json"

// SC-C4 part C (C4): the desktop app's share header (out/sc-c4-part-c.md).

// MsgShareControlRequest asks the workspace to hand control of the share that
// holds PaneID to ToUserID.
type MsgShareControlRequest struct {
	PaneID   string `json:"pane_id"`
	ToUserID string `json:"to_user_id"`
}

// MsgShareControlReply: ControllerUserID on success; Code (bad_request |
// forbidden | not_found | conflict | error) and Error otherwise.
type MsgShareControlReply struct {
	ControllerUserID string `json:"controller_user_id,omitempty"`
	Code             string `json:"code,omitempty"`
	Error            string `json:"error,omitempty"`
}

// MsgShareFollowRequest turns following on or off for the mirror holding PaneID.
type MsgShareFollowRequest struct {
	PaneID string `json:"pane_id"`
	On     bool   `json:"on"`
}

// MsgShareFollowReply answers MsgShareFollowRequest.
type MsgShareFollowReply struct {
	Following bool   `json:"following"`
	Code      string `json:"code,omitempty"`
	Error     string `json:"error,omitempty"`
}

// MsgSharePresenceEvent is a share's presence for local clients: the share,
// its local pane ids, and the server's presence document as sent.
type MsgSharePresenceEvent struct {
	ShareID  string          `json:"share_id"`
	PaneIDs  []string        `json:"pane_ids"`
	Presence json.RawMessage `json:"presence"`
	// MeUserID is this daemon's own user id on the server ("" until known).
	MeUserID string `json:"me_user_id,omitempty"`
}
