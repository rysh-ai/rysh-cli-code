// SPDX-License-Identifier: Apache-2.0

package actors

// APPROVE-ROUTE (sprint 0.2.35, channels part): the chat notice of a held
// approval names its route (channels.ApprovalRouteNote), and at the route's
// escalation time a still-open approval gets one line in the notice's thread
// (channels.ApprovalEscalatedNote). The daemon decides the route; the
// humanoid only says it. Answer rules do not change.

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/worktree"
)

// approvalEscalateMsg wakes the mailbox at a held approval's escalation time.
type approvalEscalateMsg struct{ requestID string }

// requestApprovalRoute reads the route the daemon put on the request
// (msg.MsgApprovalRequest.Route). It escalates escalate_after_sec after it
// is read here, which is when the request is held; no wait: never.
func requestApprovalRoute(m *msg.MsgApprovalRequest) (channels.ApprovalRoute, bool) {
	if m == nil || m.Route == nil {
		return channels.ApprovalRoute{}, false
	}
	r := channels.ApprovalRoute{Owners: m.Route.Owners, Risk: m.Route.Risk, Backup: m.Route.Backup}
	if m.Route.EscalateAfterSec > 0 {
		r.EscalateAt = time.Now().Add(time.Duration(m.Route.EscalateAfterSec) * time.Second)
	}
	return r, true
}

func (h *HumanoidActor) routeOf(m *msg.MsgApprovalRequest) (channels.ApprovalRoute, bool) {
	if h.approvalRouteOf != nil {
		return h.approvalRouteOf(m)
	}
	if m != nil && m.Route == nil && h.routeFor != nil {
		m.Route = h.routeFor(*m)
	}
	return requestApprovalRoute(m)
}

// humanoidRouteFor is a humanoid's routeFor: the workspace's route, read from
// the files on disk at each request. The repository root is found once, at
// the first request, not at start (it runs git).
func humanoidRouteFor(cfg config.Config) func(msg.MsgApprovalRequest) *msg.ApprovalRoute {
	var once sync.Once
	var hook func(string, msg.MsgApprovalRequest) *msg.ApprovalRoute
	// The central org policy pointer belongs to the workspace actor; a
	// humanoid reads the org file named in config (or none).
	onDisk := policyOnDiskFor(cfg.RyshDir, cfg.Policy.OrgFile, &atomic.Pointer[string]{})
	return func(r msg.MsgApprovalRequest) *msg.ApprovalRoute {
		once.Do(func() {
			base := strings.TrimSpace(cfg.WorkingDirectory)
			if base == "" {
				base = "."
			}
			root := ""
			if worktree.IsGitRepo(base) {
				if rr, err := worktree.RepoRoot(base); err == nil {
					root = rr
				}
			}
			hook = teamApprovalsRouteFor(root, onDisk)
		})
		rt := hook("", r)
		if rt == nil || (len(rt.Owners) == 0 && rt.Backup == "") {
			return nil // nobody to route to: the notice stays as it was
		}
		return rt
	}
}

// wakeAfter delivers m to the mailbox after d.
func (h *HumanoidActor) wakeAfter(d time.Duration, m any) {
	if h.selfAfter != nil {
		h.selfAfter(d, m)
		return
	}
	if h.actorCtx == nil {
		return
	}
	sys, self := h.actorCtx.ActorSystem(), h.actorCtx.Self()
	time.AfterFunc(d, func() { sys.Root.Send(self, m) })
}

// scheduleEscalation arms the escalation line for pa, when its route has a time.
func (h *HumanoidActor) scheduleEscalation(pa *pendingApproval) {
	if pa.route == nil || pa.route.EscalateAt.IsZero() {
		return
	}
	h.wakeAfter(time.Until(pa.route.EscalateAt), &approvalEscalateMsg{requestID: pa.requestID})
}

// handleApprovalEscalate sends the escalation line once, only while the
// approval is still held, over the channel and thread of its notice.
func (h *HumanoidActor) handleApprovalEscalate(m any) {
	em, ok := m.(*approvalEscalateMsg)
	if !ok {
		return
	}
	pa := h.pendingApprovals[em.requestID]
	if pa == nil || pa.route == nil || pa.escalated {
		return
	}
	pa.escalated = true
	line := channels.ApprovalEscalatedNote(*pa.route)
	if h.activeChatPaneID != "" {
		_ = h.pub.SendPaneModeOutput(h.activeChatPaneID, h.name, "\n"+line+"\n")
	}
	if pa.inbound == nil {
		return
	}
	adapter, ok := h.adapters[pa.inbound.ChannelType]
	if !ok {
		return
	}
	out := channels.OutboundMessage{RecipientID: pa.inbound.SenderID, Content: line, ThreadID: pa.inbound.ThreadID}
	if err := adapter.Send(context.Background(), out); err != nil {
		slog.Warn("humanoid: approval escalation line send failed",
			"name", h.name, "channel", pa.inbound.ChannelType, "err", err)
	}
}
