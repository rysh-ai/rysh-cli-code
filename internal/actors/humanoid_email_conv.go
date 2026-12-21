// SPDX-License-Identifier: Apache-2.0

package actors

// EM-CONV step 2: a humanoid's drafts live on disk under the workspace, every
// admitted inbound mail is filed into the workspace thread store, and the
// owner can send or discard a draft from the web thread view.

import (
	"log/slog"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// newDraftStore opens the humanoid's draft store under
// <RyshDir>/email/drafts/<name>. With no rysh dir, a name that is not one
// path element, or a store that will not open, the drafts stay in memory as
// before EM-CONV.
func (h *HumanoidActor) newDraftStore() *channels.DraftStore {
	dir, ok := channels.EmailDraftsDir(h.cfg.RyshDir, h.name)
	if h.cfg.RyshDir == "" || !ok {
		return channels.NewDraftStore()
	}
	err := channels.EnsureEmailRoot(h.cfg.RyshDir)
	var ds *channels.DraftStore
	if err == nil {
		ds, err = channels.NewFileDraftStore(dir)
	}
	if err != nil {
		slog.Warn("humanoid: draft store not on disk, drafts kept in memory", "name", h.name, "err", err)
		return channels.NewDraftStore()
	}
	return ds
}

// fileEmailThread files an admitted inbound mail's headers into the
// workspace thread store. It is called only after every inbound gate.
func (h *HumanoidActor) fileEmailThread(m *msg.MsgHumanoidInboundMessage) {
	if m.ChannelType != "email" || h.cfg.RyshDir == "" {
		return
	}
	tm, ok := channels.EmailThreadMessageFromInbound(m.SenderID, m.Metadata)
	if !ok {
		return
	}
	err := channels.EnsureEmailRoot(h.cfg.RyshDir)
	var st *channels.EmailThreadStore
	if err == nil {
		st, err = channels.SharedEmailThreads(channels.EmailThreadsDir(h.cfg.RyshDir))
	}
	if err == nil {
		_, err = st.Add(tm)
	}
	if err != nil {
		slog.Warn("humanoid: mail not filed into its thread", "name", h.name, "err", err)
	}
}

// handleEmailDraftAct sends or discards one draft on the owner's word from
// the web thread view; the outcome goes to humanoid.<name>.email.draft.
func (h *HumanoidActor) handleEmailDraftAct(m *msg.MsgHumanoidEmailDraftAct) {
	name, pub := h.name, h.pub
	h.emailDraftAct(m, func(r *msg.MsgHumanoidEmailDraftActReply) {
		if err := pub.Send(msg.T("humanoid", name, "email", "draft"), r); err != nil {
			slog.Warn("humanoid: publish email draft reply failed", "name", name, "err", err)
		}
	})
}

// emailDraftAct checks the act on the actor goroutine and answers through
// respond; a send runs off it, like handleEmailCompose. Email drafts only:
// any other id, channel or action is refused and sends nothing.
func (h *HumanoidActor) emailDraftAct(m *msg.MsgHumanoidEmailDraftAct, respond func(*msg.MsgHumanoidEmailDraftActReply)) {
	reply := &msg.MsgHumanoidEmailDraftActReply{HumanoidName: h.name, DraftID: m.DraftID, Action: m.Action}
	refuse := func(why string) { reply.Err = why; respond(reply) }
	drafts := h.drafts
	if drafts == nil {
		refuse("this humanoid keeps no drafts")
		return
	}
	d, ok := drafts.Get(m.DraftID)
	if !ok {
		refuse("draft not found")
		return
	}
	if d.Channel != "email" {
		refuse("not an e-mail draft")
		return
	}
	switch m.Action {
	case "discard":
		if err := drafts.Discard(m.DraftID); err != nil {
			refuse(err.Error())
			return
		}
		reply.Ok = true
		respond(reply)
	case "send":
		adapter := h.uiMailbox()
		if adapter == nil {
			refuse("no email channel configured")
			return
		}
		// M-1 (security-lead 16220): check the digest the owner saw and
		// approve in one locked step, then send that checked copy, so an edit
		// racing this act is either refused here or not in what goes out.
		c, err := drafts.ApproveIfDigest(m.DraftID, m.Digest)
		if err != nil {
			refuse(err.Error())
			return
		}
		go func() {
			err := adapter.SendEmail(c.To, c.Subject, c.Body, c.InReplyTo, c.Attachments)
			drafts.SendDone(c.ID, err)
			if err != nil {
				reply.Err = err.Error()
			} else {
				reply.Ok = true
			}
			respond(reply)
		}()
	default:
		refuse(`action must be "send" or "discard"`)
	}
}
