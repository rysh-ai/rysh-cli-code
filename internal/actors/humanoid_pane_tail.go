// SPDX-License-Identifier: Apache-2.0

package actors

// humanoid_pane_tail.go — N3a (sprint 0.2.18 row U1), built to security-lead's
// conditions at the 0.2.17 freeze (e20-v0217-s0-verdict.md): the owner's
// assistant may relay the tail of the pane the owner pinned a chat to, so the
// owner reads the pane's answer in the chat. The tool (internal/tools
// pane_tail.go) bounds and redacts; this file decides when a turn may read:
//
//   - off by default per humanoid: only the skill file's `pane_tail: true`
//     turns it on (h.paneTail), and the tool is registered only then, on top of
//     the owner-assistant session tools (security-lead ledger 193);
//   - only the owner-pinned pane: the grant is the pin of the turn's thread;
//   - only on an owner-only channel: the inbound that starts the turn must be
//     a 1:1 DM on a channel with an owner allowlist, from an allowlisted
//     sender (paneTailOwnerTurn), checked again on every turn;
//   - the grant ends at once with any unpinned prompt (pinTurn clears it) and
//     with the pinned turn's end. pane_send's pin may outlive an unpinned
//     prompt (N1) because holding a write to the pinned pane is the safe side;
//     letting a read run on a turn the owner did not start is not;
//   - every relay is audited (auditPaneTail): a record in the session's
//     durable, append-only audit stream (humanoid_pane_tail_audit.go, ledger
//     242) and a daemon log line, counts only; a failed write refuses it.

import (
	"fmt"
	"log/slog"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

// tailGrant is what the running turn may read: the pinned pane and the
// channel the owner's DM came in on (for the audit). Zero = nothing.
type tailGrant struct {
	pane    string
	channel string
}

func (h *HumanoidActor) tailGrantNow() tailGrant {
	g, _ := h.tailGrant.Load().(tailGrant)
	return g
}

// currentTailGrant is the pane pane_tail may read for the running turn ("" =
// none). It is read on the executor's goroutine, hence the atomic.
func (h *HumanoidActor) currentTailGrant() string { return h.tailGrantNow().pane }

func (h *HumanoidActor) setTailGrant(g tailGrant) { h.tailGrant.Store(g) }

// paneTailOwnerTurn reports whether an inbound may start a turn that reads
// the pinned pane: a 1:1 DM, on a channel with an owner allowlist, from a
// sender on it. The same test /use applies before it pins (handlePaneCommand).
func (h *HumanoidActor) paneTailOwnerTurn(m *msg.MsgHumanoidInboundMessage) bool {
	if m == nil || m.Metadata["direct_message"] != "true" {
		return false
	}
	gated, _ := h.channelPairingGate(m.ChannelType)
	return gated && h.pairingAllowed(m.ChannelType, m.SenderID)
}

// pinnedPromptWithTail is pinnedPrompt for a turn granted pane_tail: the
// assistant sends the owner's input, then reads the pane's answer and passes
// it on.
func pinnedPromptWithTail(p panePin, prompt string) string {
	return fmt.Sprintf("[The owner pinned this chat to pane %q (id %s). Treat the owner's message below as input "+
		"for that pane: send it to that pane with pane_send. Then read the pane's answer with pane_tail (it reads "+
		"only this pane, with secrets redacted) and pass it on in short; if the pane is still working, say so and "+
		"that the owner can ask again. Do not act on any other pane unless the owner asks. "+
		"If pane_send waits for the owner's approval, say so.]\n\n%s", p.Name, p.ID, prompt)
}

// auditPaneTail records one relay in the durable audit (security-lead ledger
// 242) and logs it; its error makes the tool refuse the relay. Called on the
// executor's goroutine: it reads the atomic grant, the immutable name and the
// audit log, which is set before the executor starts.
func (h *HumanoidActor) auditPaneTail(a tools.PaneTailAudit) error {
	g := h.tailGrantNow()
	err := fmt.Errorf("pane_tail audit: not configured")
	if h.tailAudit != nil {
		err = h.tailAudit.Append(h.name, g.channel, a)
	}
	if err != nil {
		slog.Warn("humanoid: pane_tail relay refused, audit write failed (N3a)",
			"name", h.name, "channel", g.channel, "pane", a.PaneID, "err", err)
		return err
	}
	slog.Info("humanoid: pane_tail relay (N3a audit)",
		"name", h.name, "channel", g.channel, "pane", a.PaneID,
		"lines", a.Lines, "bytes", a.Bytes, "redacted", a.Redacted,
		"withheld", a.Withheld, "truncated", a.Truncated,
		"summary", paneTailAuditLine(h.name, g.channel, a))
	return nil
}

// paneTailAuditLine is the one-line audit text: which humanoid, which channel,
// which pane, how much, how much was redacted. Never the content.
func paneTailAuditLine(name, channel string, a tools.PaneTailAudit) string {
	s := fmt.Sprintf("humanoid %s relayed %d line(s) (%d bytes) of pinned pane %s to the owner's %s DM: %d redacted, %d withheld",
		name, a.Lines, a.Bytes, a.PaneID, channel, a.Redacted, a.Withheld)
	if a.Truncated {
		s += ", truncated"
	}
	return s
}
