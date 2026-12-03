// SPDX-License-Identifier: Apache-2.0

package actors

// HF-2i (security-lead ledger 500): the owner assistant's pane_send (types
// into any pane) and rysh_command (## commands) bypass the contact sandbox,
// so they reach the agent only when every configured channel authenticates
// its sender, and even then HF-1 gates them by default. An e-mail turn never
// reaches them: e-mail's From is spoofable without DMARC.

import (
	"slices"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// strongIdentityChannels are the channel types a reviewer has read as
// authenticating their sender (ledger 193). A new channel type is weak until
// it is added here and to authenticatedSenderChannels on purpose.
var strongIdentityChannels = []string{"slack", "teams", "telegram", "whatsapp"}

func TestEveryChannelTypeDecidesTheSessionToolsOnPurpose(t *testing.T) {
	on := msg.ChannelConfig{Enabled: true}
	for _, ch := range channels.ValidChannelTypes {
		strong := slices.Contains(strongIdentityChannels, ch)
		if got := humanoidSessionTools("assistant", map[string]msg.ChannelConfig{ch: on}); got != strong {
			t.Errorf("assistant on %s: pane_send/rysh_command present = %v, want %v", ch, got, strong)
		}
		// Next to e-mail, no channel brings them back.
		if humanoidSessionTools("assistant", map[string]msg.ChannelConfig{ch: on, "email": on}) {
			t.Errorf("assistant on %s + email holds pane_send/rysh_command", ch)
		}
	}
	for ch := range authenticatedSenderChannels {
		if !slices.Contains(strongIdentityChannels, ch) {
			t.Errorf("%s was added to authenticatedSenderChannels without this test's review list", ch)
		}
	}
}

// On a strong channel the tools exist, and HF-1 still holds every call for
// the owner's approval unless the skill file opts in.
func TestStrongChannelSessionToolsStayGatedByDefault(t *testing.T) {
	for _, ch := range strongIdentityChannels {
		h := &HumanoidActor{name: "assistant", profile: "assistant",
			contacts: map[string]msg.ChannelConfig{ch: {Enabled: true}}}
		var f fakeApprover
		h.configureToolApproval(&f)
		for _, tool := range []string{"pane_send", "rysh_command"} {
			if !slices.Contains(f.gated, tool) {
				t.Errorf("assistant on %s: %s runs ungated by default", ch, tool)
			}
		}
	}
}
