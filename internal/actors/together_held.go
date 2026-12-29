// SPDX-License-Identifier: Apache-2.0

package actors

// SHARED-PANES A3 (root out/shared-panes/DESIGN.md §8, TG-11 data): a together
// request held after the local yes, as live-only pane meta for the app's share
// header. Display only; the approval gate never reads it.

import (
	"strconv"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// paneTogether is the pane's held together request, if any. Owned by the
// actor goroutine.
type paneTogether struct {
	id    string
	until int64 // unix millis
}

// applyTogetherHeld records the bridge's held state of the pane's together request.
func (p *PaneActor) applyTogetherHeld(m *msg.MsgPaneTogetherHeld) {
	if m == nil || m.PaneID != p.id || m.RequestID == "" {
		return
	}
	switch {
	case m.On:
		if p.together.id == m.RequestID && p.together.until == m.Until {
			return
		}
		p.together = paneTogether{id: m.RequestID, until: m.Until}
	case p.together.id == m.RequestID:
		p.together = paneTogether{}
	default:
		return
	}
	p.notifyLayoutDirty()
}

// addTogetherMeta adds the two keys while a together request is held and its
// gate has not timed out.
func (p *PaneActor) addTogetherMeta(out map[string]string) {
	if !p.togetherShown() {
		return
	}
	out[domain.PaneMetaApprovalTogether] = domain.ApprovalTogetherWaiting
	out[domain.PaneMetaApprovalTogetherUntil] = strconv.FormatInt(p.together.until, 10)
}

func (p *PaneActor) togetherShown() bool {
	return p.together.id != "" && (p.together.until == 0 || time.Now().UnixMilli() < p.together.until)
}

// teamApprovalsHeld is the bridge's Held hook: one MsgPaneTogetherHeld on the
// pane's own inbox.
func teamApprovalsHeld(pub *msg.NATSPublisher) func(paneID, requestID string, until time.Time, on bool) {
	return func(paneID, requestID string, until time.Time, on bool) {
		if pub == nil || paneID == "" || requestID == "" {
			return
		}
		m := &msg.MsgPaneTogetherHeld{PaneID: paneID, RequestID: requestID, On: on}
		if on && !until.IsZero() {
			m.Until = until.UnixMilli()
		}
		_ = pub.Send(msg.T("pane", paneID, "inbox"), m)
	}
}
