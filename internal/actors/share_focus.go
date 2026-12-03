// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

// SC-C4 part C (C2; out/sc-c4-part-c.md, security-lead ledger 436): the
// sharer's rysh tells viewers which pane it is on, so a viewer who follows
// moves with it. Only pane ids inside the share's scope, only on a change, at
// most 5 per second with the last one winning. The server lets only the
// share's registrant publish on .focus and re-stamps the sender.

// shareFocusWindow is the least time between two focus messages (<= 5/s).
const shareFocusWindow = 200 * time.Millisecond

// shareFocus decides when a focus change goes out.
type shareFocus struct {
	now      func() time.Time
	lastSent string
	sentAt   time.Time
}

// next is the pane id to send now, if any: active when it is in scope, not
// the last one sent, and the window since the last send has passed. A change
// held by the window goes out on a later call (the layout loop ticks).
func (f *shareFocus) next(active string, scope map[string]bool) (string, bool) {
	if active == "" || !scope[active] || active == f.lastSent {
		return "", false
	}
	now := time.Now
	if f.now != nil {
		now = f.now
	}
	t := now()
	if !f.sentAt.IsZero() && t.Sub(f.sentAt) < shareFocusWindow {
		return "", false
	}
	f.lastSent, f.sentAt = active, t
	return active, true
}

// maybePublishFocus publishes the shared tab's active pane when it changed.
// seen are the panes in the layout document; a lane, group or pane share also
// needs the pane to be one of its own.
func (u *UpstreamShareActor) maybePublishFocus(active string, seen map[string]bool) {
	scope := seen
	if u.entityType != "tab" {
		scope = map[string]bool{}
		for id := range seen {
			if slices.Contains(u.paneIDs, id) {
				scope[id] = true
			}
		}
	}
	id, ok := u.focus.next(active, scope)
	if !ok {
		return
	}
	if u.focusPub != nil {
		u.focusPub(id)
		return
	}
	u.publishFocus(id)
}

// publishFocus sends {pane_id} on ws.<ws>.share.<id>.focus.
func (u *UpstreamShareActor) publishFocus(paneID string) {
	if u.remoteNC == nil || !u.connected {
		return
	}
	data, err := json.Marshal(map[string]string{"pane_id": paneID})
	if err != nil {
		return
	}
	if err := u.remoteNC.Publish(fmt.Sprintf("ws.%s.share.%s.focus", u.workspace, u.shareID), data); err != nil {
		slog.Warn("upstream-share: publish focus failed", "shareID", u.shareID, "err", err)
	}
}
