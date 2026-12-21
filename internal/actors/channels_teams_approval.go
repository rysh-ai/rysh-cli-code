// SPDX-License-Identifier: Apache-2.0

package actors

// Teams approval cards (channels, MS-TEAMS, sprint 0.2.27).
//
// On Teams the approval notice is an Adaptive Card with Approve / Reject
// buttons (channels/teams_approval.go). A press decides a held approval only
// when all of these hold:
//   T4 the notice went out as a card and the adapter reported its token,
//      which is kept on the held approval (pendingApproval.cardToken);
//   T5 the press carries exactly that token, on the conversation the
//      approval was held for, from the sender it was held for (sameThread);
//      a press never falls back to "the oldest approval on this thread", so a
//      press on an older card cannot decide a newer approval;
//   T6 a press that matches no held approval (already decided, another
//      member's, another chat's) is dropped, not queued as a prompt.
// A typed "yes" in the Teams chat keeps deciding like on any chat thread.

import (
	"crypto/subtle"
	"log/slog"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// teamsCardToken is the approval token a Teams card press carries, else "".
func teamsCardToken(m *msg.MsgHumanoidInboundMessage) string {
	if m == nil || m.ChannelType != "teams" || m.Metadata == nil || m.Metadata["approval_card"] != "true" {
		return ""
	}
	return m.Metadata["approval_token"]
}

// teamsCardApproval returns the held approval a card press decides (T5), else nil.
func (h *HumanoidActor) teamsCardApproval(from *msg.MsgHumanoidInboundMessage, token string) *pendingApproval {
	for _, pa := range h.pendingApprovals {
		if pa.inbound == nil || pa.inbound.ChannelType != "teams" || pa.cardToken == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(pa.cardToken), []byte(token)) != 1 {
			continue
		}
		if !sameThread(pa.inbound, from) {
			slog.Info("humanoid: teams card press refused", "name", h.name,
				"reason", "pressed by another sender or in another conversation")
			return nil
		}
		return pa
	}
	return nil
}

// teamsStaleCardPress reports a card press that decides nothing (T6): it is
// dropped rather than queued as a prompt.
func (h *HumanoidActor) teamsStaleCardPress(m *msg.MsgHumanoidInboundMessage) bool {
	tok := teamsCardToken(m)
	return tok != "" && h.teamsCardApproval(m, tok) == nil
}
