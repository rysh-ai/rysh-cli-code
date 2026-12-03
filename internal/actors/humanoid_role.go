// SPDX-License-Identifier: Apache-2.0

package actors

// Role agents (G15a, design note out/channels-g15a-design.md).
//
// A humanoid whose skill file has a role: block is a role agent:
//   - it remembers in its own store (<RyshDir>/memory/roles/<name>), injected
//     into its prompt at start;
//   - it may hand tasks to the roles listed in role.handoff, through the
//     registry (policy, running and active checks), at most 10 an hour;
//   - nothing it drafts for Slack goes out until a Slack approver (the slack
//     allowlist) answers yes in the thread of the approval DM; rysh then posts
//     exactly the draft. No other path approves a role's draft.

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/agentic"
	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/memory"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

const (
	// roleSlackTimeout bounds one Slack call made for an approval.
	roleSlackTimeout = 10 * time.Second
	// rolePreviewMax caps the draft text quoted in the approval DM.
	rolePreviewMax = 300
)

// roleDraftMsg tells the mailbox a role drafted a Slack post.
type roleDraftMsg struct{ draft channels.Draft }

// roleSend is one approval DM: which draft it asks about, and whom.
type roleSend struct {
	draftID  string
	approver string
}

// startRole switches the role behaviour on. It runs on the mailbox.
func (h *HumanoidActor) startRole() error {
	if h.role == nil {
		return nil
	}
	st, err := memory.OpenRole(h.cfg.RyshDir, h.name)
	if err != nil {
		return fmt.Errorf("role agent %s: %w", h.name, err)
	}
	h.roleMemory = st
	h.roleSends = map[string]*roleSend{}
	if h.actorCtx != nil {
		sys, self, reg := h.actorCtx.ActorSystem(), h.actorCtx.Self(), h.parent
		if h.roleSelf == nil {
			h.roleSelf = func(m any) { sys.Root.Send(self, m) }
		}
		if h.handoffSend == nil && reg != nil {
			h.handoffSend = func(m *msg.MsgHumanoidPrompt) error { sys.Root.Send(reg, m); return nil }
		}
	}
	if h.drafts == nil {
		h.drafts = channels.NewDraftStore()
	}
	h.watchRoleDrafts()
	h.watchCompany()
	return nil
}

// watchRoleDrafts asks for approval of each Slack draft the role makes. The
// hook runs on the tool goroutine, so it only hands the draft to the mailbox.
func (h *HumanoidActor) watchRoleDrafts() {
	if h.role == nil || h.drafts == nil {
		return
	}
	deliver := h.roleSelf
	h.drafts.OnCreate = func(d channels.Draft) {
		if d.Channel == "slack" && deliver != nil {
			deliver(&roleDraftMsg{draft: d})
		}
	}
}

// handleRoleMsg handles a role message on the mailbox.
func (h *HumanoidActor) handleRoleMsg(m any) {
	if dm, ok := m.(*roleDraftMsg); ok {
		h.askRoleApproval(dm.draft)
	}
}

type slackIDSender interface {
	SendWithID(ctx context.Context, outbound channels.OutboundMessage) (channels.SentMessage, error)
}

func preview(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}

// askRoleApproval DMs each Slack approver about one draft. With no approver
// (or no Slack), the draft is dropped: a role cannot post unapproved.
func (h *HumanoidActor) askRoleApproval(d channels.Draft) {
	approvers := h.contacts["slack"].Allowlist
	sender, ok := h.adapters["slack"].(slackIDSender)
	if len(approvers) == 0 || !ok {
		h.drafts.Delete(d.ID)
		h.roleNote(fmt.Sprintf("[role %s] draft %s dropped: no Slack approver (add your Slack user id to contacts.slack.allowlist)", h.name, d.ID))
		return
	}
	text := fmt.Sprintf("[approval required] %s wants to post in %s:\n%s\nReply yes or no in this thread (%s).",
		h.name, d.To, preview(d.Body, rolePreviewMax), d.ID)
	asked := 0
	for _, a := range approvers {
		ctx, cancel := context.WithTimeout(context.Background(), roleSlackTimeout)
		sent, err := sender.SendWithID(ctx, channels.OutboundMessage{RecipientID: a, Content: text})
		cancel()
		if err != nil || sent.ID == "" {
			slog.Warn("role: approval DM failed", "role", h.name, "draft", d.ID, "err", err)
			continue
		}
		h.roleSends[sent.ID] = &roleSend{draftID: d.ID, approver: a}
		asked++
	}
	if asked == 0 {
		h.drafts.Delete(d.ID)
		h.roleNote(fmt.Sprintf("[role %s] draft %s dropped: the approval DM could not be sent", h.name, d.ID))
	}
}

// handleRoleSendReply takes an approver's answer in the thread of an approval
// DM. It reports whether the message was such an answer (and so is consumed).
func (h *HumanoidActor) handleRoleSendReply(m *msg.MsgHumanoidInboundMessage) bool {
	if h.role == nil || m.ChannelType != "slack" || m.Metadata == nil {
		return false
	}
	thread := m.Metadata["thread_ts"]
	rs := h.roleSends[thread]
	if thread == "" || rs == nil {
		return false
	}
	if m.SenderID != rs.approver {
		return true // only the approver it was sent to may answer
	}
	reply := func(text string) {
		ctx, cancel := context.WithTimeout(context.Background(), roleSlackTimeout)
		defer cancel()
		if a := h.adapters["slack"]; a != nil {
			_ = a.Send(ctx, channels.OutboundMessage{RecipientID: m.Metadata["channel"], ThreadID: thread, Content: text})
		}
	}
	switch strings.ToLower(strings.TrimSpace(m.Content)) {
	case "y", "yes", "approve", "approved", "confirm", "confirmed", "ok":
	case "n", "no", "reject", "rejected", "deny", "denied":
		h.drafts.Delete(rs.draftID)
		h.forgetRoleDraft(rs.draftID)
		reply("Discarded.")
		h.roleNote(fmt.Sprintf("[role %s] draft %s rejected by the Slack approver", h.name, rs.draftID))
		return true
	default:
		reply("Reply yes to post it, or no to discard it.")
		return true
	}
	d, ok := h.drafts.Get(rs.draftID)
	if !ok {
		h.forgetRoleDraft(rs.draftID)
		reply("That draft is gone.")
		return true
	}
	h.drafts.Approve(rs.draftID)
	ctx, cancel := context.WithTimeout(context.Background(), roleSlackTimeout)
	err := h.adapters["slack"].Send(ctx, channels.OutboundMessage{
		RecipientID: d.To, ThreadID: d.InReplyTo, Content: channels.ToSlackMrkdwn(d.Body)})
	cancel()
	if err != nil {
		reply("Posting failed: " + err.Error())
		return true
	}
	h.drafts.Delete(rs.draftID)
	h.forgetRoleDraft(rs.draftID)
	reply("Posted.")
	slog.Info("role: approved draft posted", "role", h.name, "draft", rs.draftID, "approver", m.SenderID)
	return true
}

// forgetRoleDraft drops every approval DM about one draft.
func (h *HumanoidActor) forgetRoleDraft(id string) {
	for ts, rs := range h.roleSends {
		if rs.draftID == id {
			delete(h.roleSends, ts)
		}
	}
}

// roleNote shows a role event in the humanoid's chat pane, if it has one.
func (h *HumanoidActor) roleNote(text string) {
	slog.Info("role: "+text, "role", h.name)
	if h.activeChatPaneID != "" && h.pub != nil {
		_ = h.pub.SendPaneRyshOutput(h.activeChatPaneID, "\n"+text+"\n")
	}
}

// roleHandoff hands a task to another role through the registry. The tool has
// already checked the allow-list, cleaned the task and applied the rate limit.
func (h *HumanoidActor) roleHandoff(role, task string) error {
	if h.handoffSend == nil {
		return fmt.Errorf("the humanoid registry is not reachable")
	}
	return h.handoffSend(&msg.MsgHumanoidPrompt{HumanoidName: role, Prompt: "[hand-off from " + h.name + "] " + task})
}

// applyRoleTools adds the role's memory store and hand-off tool.
func (h *HumanoidActor) applyRoleTools(ct *agentic.HumanoidChannelTools) {
	if h.role == nil {
		return
	}
	ct.RoleMemory = h.roleMemory
	ct.Handoff = tools.NewHandoffTool(h.role.Handoff, h.roleHandoff)
	if h.companyWorkspace() {
		ct.CompanyRead = tools.NewCompanyReadTool(h.fetchCompany) // G15b: read-only
	}
}
