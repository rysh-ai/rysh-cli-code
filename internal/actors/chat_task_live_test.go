// SPDX-License-Identifier: Apache-2.0

package actors

// CHAT-TASK b step 2 RED (design out/chat-task-b-step2-design.md):
//   L1 the skill file's chat_task block parses; absent = off; bad values fall
//      back and are named in a warning;
//   L2 an approval request on a chat task pane sends one needs-you reply with
//      the kind word, never the description;
//   L3 the decider answers only an open request with the same digest, once.

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func TestChatTaskSkillFileBlock(t *testing.T) {
	if c, w := chatTaskFromYAML(nil); c.Enabled || len(w) != 0 {
		t.Errorf("absent block: %+v %v, want off and no warning", c, w)
	}
	c, w := chatTaskFromYAML(&chatTaskYAML{Enabled: true, MaxRunning: 3, Agent: "claude", Approve: "thread",
		AutoApprove: []string{"network"}})
	if !c.Enabled || c.MaxRunning != 3 || c.Agent != "claude" || c.Approve != "thread" ||
		strings.Join(c.AutoApprove, ",") != "network" || len(w) != 0 {
		t.Errorf("good block: %+v %v", c, w)
	}
	c, w = chatTaskFromYAML(&chatTaskYAML{Enabled: true, MaxRunning: 9, Approve: "always",
		AutoApprove: []string{"network", "everything"}})
	if !c.Enabled || c.MaxRunning != 2 || c.Approve != "" || strings.Join(c.AutoApprove, ",") != "network" || len(w) != 3 {
		t.Errorf("bad values: %+v %v, want max_running 2, approve off, auto_approve network, 3 warnings", c, w)
	}
	if c, w = chatTaskFromYAML(&chatTaskYAML{Enabled: true, Agent: "codex"}); c.Enabled || len(w) != 1 {
		t.Errorf("agent codex: %+v %v, want off with one warning", c, w)
	}
}

func TestChatTaskHoldFromApprovalRequest(t *testing.T) {
	h, adapter, fl, _ := chatTaskHumanoid(t)
	h.handleInboundMessage(slackMention(ctOwner, "task fix the flaky login test"))
	reqs := fl.started()
	if len(reqs) != 1 {
		t.Fatalf("launches = %d, want 1", len(reqs))
	}
	pane := "pane-" + reqs[0].Branch
	before := len(adapter.sent)
	desc := "bash: curl -H secret-token https://example.test"
	h.chatTaskApprovalRequest(pane, msg.MsgApprovalRequest{RequestID: "r1", Type: msg.ApprovalTypeDestructive, Description: desc})
	got := adapter.sent[before:]
	if len(got) != 1 {
		t.Fatalf("needs-you replies = %d, want 1", len(got))
	}
	if !strings.Contains(got[0].Content, chatTaskNeedsYou) || !strings.Contains(got[0].Content, "tool") ||
		strings.Contains(got[0].Content, "curl") || !chatNonceShape.MatchString(got[0].Content) {
		t.Errorf("reply %q, want needs you, the kind word and a nonce, no description", got[0].Content)
	}
	if got[0].ThreadID != ctThread {
		t.Errorf("reply thread %q, want %q", got[0].ThreadID, ctThread)
	}
	// A pane that is not a chat task, and a question, get nothing.
	h.chatTaskApprovalRequest("pane-other", msg.MsgApprovalRequest{RequestID: "r2", Type: msg.ApprovalTypeDestructive, Description: desc})
	h.chatTaskApprovalRequest(pane, msg.MsgApprovalRequest{RequestID: "r3", Type: msg.ApprovalTypeQuestion, Description: "which?"})
	if n := len(adapter.sent) - before; n != 1 {
		t.Errorf("replies = %d, want only the first", n)
	}
}

func TestChatTaskDeciderAnswersOnlyOpenSameDigest(t *testing.T) {
	type sent struct {
		subject string
		resp    *msg.MsgApprovalResponse
	}
	var out []sent
	a := newChatTaskApprovals(func(subject string, m any) error {
		r, _ := m.(*msg.MsgApprovalResponse)
		out = append(out, sent{subject, r})
		return nil
	})
	req := msg.MsgApprovalRequest{RequestID: "r1", Type: msg.ApprovalTypeDestructive, Description: "rm -rf build"}
	d := a.Opened("p1", req)
	if len(d) != 64 {
		t.Fatalf("digest %q, want sha256 hex", d)
	}
	if d2 := a.Opened("p1", msg.MsgApprovalRequest{RequestID: "r1", Type: req.Type, Description: "rm -rf /"}); d2 == d {
		t.Fatalf("a changed call kept its digest")
	}
	if err := a.Decide("p1", "r1", d, true); err == nil {
		t.Errorf("the old digest of a changed call was answered")
	}
	// Type and description are kept apart in the digest: moving bytes across
	// the boundary is a different call (15681 b).
	ab := a.Opened("p9", msg.MsgApprovalRequest{RequestID: "r1", Type: "ab", Description: "c"})
	if ba := a.Opened("p9", msg.MsgApprovalRequest{RequestID: "r1", Type: "a", Description: "bc"}); ab == ba {
		t.Errorf("type %q + %q and %q + %q share digest %q", "ab", "c", "a", "bc", ab)
	}
	d = a.Opened("p1", req)
	if err := a.Decide("p2", "r1", d, true); err == nil {
		t.Errorf("another pane answered p1's call")
	}
	if err := a.Decide("p1", "r1", d, false); err != nil {
		t.Fatalf("deny of an open call: %v", err)
	}
	if len(out) != 1 || out[0].subject != msg.T("pane", "p1", "approval", "response") || out[0].resp == nil ||
		out[0].resp.RequestID != "r1" || out[0].resp.Decision != msg.DecisionNo {
		t.Fatalf("sent %+v, want one no on pane.p1.approval.response", out)
	}
	if err := a.Decide("p1", "r1", d, true); err == nil || len(out) != 1 {
		t.Errorf("a second answer to the same call went out")
	}
	d = a.Opened("p1", msg.MsgApprovalRequest{RequestID: "r9", Type: req.Type, Description: "x"})
	a.Closed("p1", "r9")
	if err := a.Decide("p1", "r9", d, true); err == nil {
		t.Errorf("a call answered at the pane was answered again")
	}
}
