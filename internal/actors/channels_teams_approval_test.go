// SPDX-License-Identifier: Apache-2.0

package actors

// MS-TEAMS (sprint 0.2.27): which approval a Teams card press resolves.
//   T4 a Teams notice is sent as an approval card (OutboundKindApproval) and
//      the token the adapter reports is kept on the held approval;
//   T5 a press (approval_token set) resolves only the approval whose card
//      carries that token, held on the same conversation for the same sender;
//      it never falls back to "oldest approval on this thread";
//   T6 a press that matches nothing (a decided or foreign card) is dropped,
//      not queued as a prompt;
//   typed "yes" in the Teams chat keeps working as on any chat thread.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/channels/fakeplatform"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

const (
	tmOwner = "29:owner"
	tmConv  = "a:dm-owner"
	tmTokA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tmTokB  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// cardAdapter reports a fixed approval token for an approval-kind send.
type cardAdapter struct {
	*captureAdapter
	token string
}

func (a *cardAdapter) Type() string { return "teams" }
func (a *cardAdapter) SendWithID(ctx context.Context, m channels.OutboundMessage) (channels.SentMessage, error) {
	sent := channels.SentMessage{ID: "act-notice", Channel: m.ThreadID}
	if m.Kind == channels.OutboundKindApproval {
		sent.ApprovalToken = a.token
	}
	return sent, a.captureAdapter.Send(ctx, m)
}

func teamsInbound(text string) *msg.MsgHumanoidInboundMessage {
	return &msg.MsgHumanoidInboundMessage{
		ChannelType: "teams", SenderID: tmOwner, ThreadID: tmConv, Content: text,
		Metadata: map[string]string{"conversation_id": tmConv, "direct_message": "true"},
	}
}

func teamsPress(token, decision string) *msg.MsgHumanoidInboundMessage {
	m := teamsInbound(decision)
	m.Metadata["approval_card"] = "true"
	m.Metadata["approval_token"] = token
	return m
}

// teamsApprovalHumanoid holds req-a (card token A, older) and req-b (card
// token B, newer) on the owner's Teams chat.
func teamsApprovalHumanoid() *HumanoidActor {
	held := func(id, tok string, at time.Time) *pendingApproval {
		return &pendingApproval{requestID: id, at: at, cardToken: tok, inbound: teamsInbound("deploy please")}
	}
	return &HumanoidActor{
		name:     "assistant",
		contacts: map[string]msg.ChannelConfig{"teams": {Enabled: true, Allowlist: []string{tmOwner}}},
		pendingApprovals: map[string]*pendingApproval{
			"req-a": held("req-a", tmTokA, time.Unix(1700000000, 0)),
			"req-b": held("req-b", tmTokB, time.Unix(1700000100, 0)),
		},
	}
}

func TestChannelsTeamsHoldApprovalSendsACardAndKeepsItsToken(t *testing.T) {
	ca := &cardAdapter{captureAdapter: &captureAdapter{inbound: make(chan channels.InboundMessage)}, token: tmTokA}
	h := &HumanoidActor{name: "assistant", adapters: map[string]channels.ChannelAdapter{"teams": ca}, lastInbound: teamsInbound("deploy please")}
	h.holdApproval(&msg.MsgApprovalRequest{RequestID: "req-t4", Description: "bash: make deploy"}, true)
	if len(ca.sent) != 1 {
		t.Fatalf("notice sends = %d, want 1", len(ca.sent))
	}
	if ca.sent[0].Kind != channels.OutboundKindApproval {
		t.Errorf("notice Kind = %q, want %q", ca.sent[0].Kind, channels.OutboundKindApproval)
	}
	if !strings.Contains(ca.sent[0].Content, "Approve") {
		t.Errorf("notice text %q does not point at the card buttons", ca.sent[0].Content)
	}
	if got := h.pendingApprovals["req-t4"].cardToken; got != tmTokA {
		t.Errorf("cardToken = %q, want the token the adapter reported", got)
	}
}

// Other channels keep the plain notice.
func TestChannelsTeamsCardKindOnlyOnTeams(t *testing.T) {
	ca := &cardAdapter{captureAdapter: &captureAdapter{inbound: make(chan channels.InboundMessage)}, token: tmTokA}
	in := &msg.MsgHumanoidInboundMessage{ChannelType: "telegram", SenderID: "42", ThreadID: "42"}
	h := &HumanoidActor{name: "assistant", adapters: map[string]channels.ChannelAdapter{"telegram": ca}, lastInbound: in}
	h.holdApproval(&msg.MsgApprovalRequest{RequestID: "req-tg", Description: "bash: ls"}, true)
	if len(ca.sent) != 1 || ca.sent[0].Kind != channels.OutboundKindMessage {
		t.Fatalf("telegram notice = %+v, want one plain message", ca.sent)
	}
	if got := h.pendingApprovals["req-tg"].cardToken; got != "" {
		t.Errorf("cardToken = %q on telegram, want empty", got)
	}
}

func TestChannelsTeamsCardPressResolvesItsOwnApproval(t *testing.T) {
	h := teamsApprovalHumanoid()
	// Token B names the NEWER approval; the thread's oldest (req-a) must not win.
	if pa := h.resolvePendingApproval(teamsPress(tmTokB, "yes")); pa == nil || pa.requestID != "req-b" {
		t.Fatalf("press B resolved %v, want req-b", pa)
	}
	if pa := h.resolvePendingApproval(teamsPress(tmTokA, "no")); pa == nil || pa.requestID != "req-a" {
		t.Fatalf("press A resolved %v, want req-a", pa)
	}
}

func TestChannelsTeamsCardPressRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(h *HumanoidActor, m *msg.MsgHumanoidInboundMessage)
	}{
		{"unknown token (decided or foreign card)", func(h *HumanoidActor, m *msg.MsgHumanoidInboundMessage) {
			m.Metadata["approval_token"] = "cccccccccccccccccccccccccccccccc"
		}},
		{"another member of the chat pressed it", func(h *HumanoidActor, m *msg.MsgHumanoidInboundMessage) { m.SenderID = "29:other" }},
		{"pressed in another conversation", func(h *HumanoidActor, m *msg.MsgHumanoidInboundMessage) { m.ThreadID = "a:dm-other" }},
		{"token on another channel type", func(h *HumanoidActor, m *msg.MsgHumanoidInboundMessage) { m.ChannelType = "slack" }},
		{"approval held without a card", func(h *HumanoidActor, m *msg.MsgHumanoidInboundMessage) {
			h.pendingApprovals["req-a"].cardToken = ""
			h.pendingApprovals["req-b"].cardToken = ""
		}},
	} {
		h := teamsApprovalHumanoid()
		m := teamsPress(tmTokA, "yes")
		tc.mod(h, m)
		if pa := h.resolvePendingApproval(m); pa != nil {
			t.Errorf("%s: resolved %s, want nothing", tc.name, pa.requestID)
		}
		if m.ChannelType == "teams" && !h.teamsStaleCardPress(m) {
			t.Errorf("%s: not reported as a stale press, so it would be queued as a prompt", tc.name)
		}
	}
}

// A typed "yes" in the Teams chat still decides, as on any chat thread.
func TestChannelsTeamsTypedYesStillResolves(t *testing.T) {
	h := teamsApprovalHumanoid()
	if pa := h.resolvePendingApproval(teamsInbound("yes")); pa == nil || pa.requestID != "req-a" {
		t.Fatalf("typed yes resolved %v, want the oldest on the thread (req-a)", pa)
	}
	if h.teamsStaleCardPress(teamsInbound("hello")) {
		t.Errorf("a typed message was reported as a stale card press")
	}
}

// Level E over the fake Bot Framework: the owner answers the notice by
// pressing Approve on the card (the intruder's press on it is refused).
func TestChannelsTeamsEndToEndCardPress(t *testing.T) {
	p, fake, hook := teamsE2EPlatformWithFake(t)
	p.approvalReply = func(from, text string) {
		tok := lastTeamsCardToken(fake)
		if tok == "" {
			t.Fatal("no approval card was posted")
		}
		fake.PressCard(*hook, from, fake.DMConversation(p.owner), tok, text)
	}
	runChannelE2E(t, p)
}

// lastTeamsCardToken is the token of the newest approval card the fake saw.
func lastTeamsCardToken(fake *fakeplatform.Teams) string {
	sends := fake.Sends()
	for i := len(sends) - 1; i >= 0; i-- {
		if sends[i].ApprovalToken != "" {
			return sends[i].ApprovalToken
		}
	}
	return ""
}

// security-lead 15393 LOW-1: a non-assistant humanoid holds no channel
// approvals, so every card press it gets is unmatched; it must not reach the
// LLM as the prompt "yes". A typed message on the same chat still does.
func TestChannelsTeamsStalePressIsNotAPromptOnAnyHumanoid(t *testing.T) {
	h, _, _ := newAssistantForTest(t, tmOwner)
	h.profile = "worker" // not the assistant profile
	h.contacts["teams"] = msg.ChannelConfig{Enabled: true, ReplyMode: "messages", Allowlist: []string{tmOwner}}
	h.mergeDeclaredAllowlists()
	llmSub, err := h.nc.SubscribeSync(h.llmPromptExecInbox)
	if err != nil {
		t.Fatalf("subscribe llm inbox: %v", err)
	}

	h.handleInboundMessage(teamsPress(tmTokA, "yes"))
	if got := drainSubject(t, llmSub, 300*time.Millisecond); len(got) != 0 {
		t.Fatalf("an unmatched card press reached the LLM (%d prompts)", len(got))
	}

	h.handleInboundMessage(teamsInbound("what is the build status?"))
	if got := drainSubject(t, llmSub, time.Second); len(got) != 1 {
		t.Fatalf("control: a typed message reached the LLM %d times, want 1", len(got))
	}
}
