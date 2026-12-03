// SPDX-License-Identifier: Apache-2.0

package teamapprove

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SC-C5b A1 (design out/surpass-c5-design.md; security-lead ledger 437,
// C5-1..C5-4): your own held call goes to your own phone on the self route
// when the team rule does not send it. Approve from the phone is its own
// opt-in (C5-1); deny is always allowed; an answer from rysh.ai shows at the
// pane (C5-3).

func selfHarness(t *testing.T) *harness {
	h := newHarness(t)
	h.policy = Policy{Trusted: true, Push: true}
	return h
}

func TestBridgeSendsSelfWhenTheTeamRuleDoesNot(t *testing.T) {
	h := selfHarness(t)
	h.b.Request(context.Background(), "p1", destructive("r1", "rm sk-fake-t1b"))
	if len(h.api.posts) != 0 || len(h.api.selfPosts) != 1 {
		t.Fatalf("team posts %d, self posts %d; want 0 and 1", len(h.api.posts), len(h.api.selfPosts))
	}
	p := h.api.selfPosts[0]
	if p.RequestID != "r1" || p.PaneID != "p1" || p.Kind != "tool" || strings.Contains(p.Summary, "sk-fake-t1b") {
		t.Fatalf("self post %+v", p)
	}
	if p.RemoteApprove == nil || *p.RemoteApprove {
		t.Fatalf("remote_approve %v, want false without notify.needs_you.approve: phone", p.RemoteApprove)
	}

	h = selfHarness(t)
	h.policy.RemoteApprove = true
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	if p := h.api.selfPosts[0]; p.RemoteApprove == nil || !*p.RemoteApprove {
		t.Fatalf("remote_approve %v, want true with the opt-in", p.RemoteApprove)
	}
}

func TestBridgeTeamWinsOverSelf(t *testing.T) {
	h := newHarness(t)
	h.policy.Push, h.policy.RemoteApprove = true, true
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	if len(h.api.posts) != 1 || len(h.api.selfPosts) != 0 {
		t.Fatalf("team posts %d, self posts %d; want 1 and 0", len(h.api.posts), len(h.api.selfPosts))
	}
	if h.api.posts[0].RemoteApprove != nil {
		t.Fatal("a team record carries remote_approve")
	}
}

func TestBridgeSendsNoSelfOutsideItsPolicy(t *testing.T) {
	for name, set := range map[string]func(h *harness){
		"push off":     func(h *harness) { h.policy.Push = false },
		"untrusted":    func(h *harness) { h.policy.Trusted = false },
		"no minted id": func(h *harness) { h.b.DaemonID = "my-session" },
		"opt-in alone": func(h *harness) { h.policy.Push, h.policy.RemoteApprove = false, true },
	} {
		h := selfHarness(t)
		set(h)
		h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
		if len(h.api.posts)+len(h.api.selfPosts) != 0 {
			t.Errorf("%s: posted", name)
		}
	}
}

// An older server has no self route (404): self approvals stay local from
// then on, and team approvals are not switched off with them.
func TestBridgeSelfRouteMissingKeepsTeamOn(t *testing.T) {
	h := selfHarness(t)
	h.api.selfErr = &StatusError{Code: 404}
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	h.b.Request(context.Background(), "p1", destructive("r2", "rm"))
	if len(h.api.selfPosts) != 1 {
		t.Fatalf("self posts %d after a 404, want 1", len(h.api.selfPosts))
	}
	if h.b.OpenFor("p1") != "" {
		t.Fatal("a refused self request is still open")
	}
	h.policy = Policy{Trusted: true, Team: true, Share: ShareControl, Push: true}
	h.b.Request(context.Background(), "p1", destructive("r3", "rm"))
	if len(h.api.posts) != 1 {
		t.Fatalf("team posts %d after a self 404, want 1", len(h.api.posts))
	}
}

func TestBridgeSelfApproveNeedsTheOptIn(t *testing.T) {
	h := selfHarness(t)
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	h.b.Request(context.Background(), "p1", destructive("r2", "rm"))
	h.b.Remote(remote(t, "r1", "approve"))
	if len(h.answers) != 0 {
		t.Fatalf("a phone approve passed without the opt-in: %v", h.answers)
	}
	if h.b.OpenFor("p1") != "r1" {
		t.Fatal("a refused approve closed the request; the pane can still answer it")
	}
	h.b.Remote(remote(t, "r2", "deny"))
	if strings.Join(h.answers, "|") != "p1:r2:"+string(msg.DecisionNo) {
		t.Fatalf("deny from the phone: %v", h.answers)
	}

	h = selfHarness(t)
	h.policy.RemoteApprove = true
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	h.b.Remote(remote(t, "r1", "approve"))
	if strings.Join(h.answers, "|") != "p1:r1:"+string(msg.DecisionYes) {
		t.Fatalf("approve with the opt-in: %v", h.answers)
	}
}

// C5-3: every answer from rysh.ai leaves a line at the pane.
func TestBridgeRemoteAnswerShowsAtThePane(t *testing.T) {
	h := selfHarness(t)
	var notes []string
	h.b.Notice = func(pane, line string) { notes = append(notes, pane+": "+line) }
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	h.b.Remote(remote(t, "r1", "deny"))
	if len(notes) != 1 || !strings.Contains(notes[0], "p1: ") || !strings.Contains(notes[0], "rysh.ai") || !strings.Contains(notes[0], "denied") {
		t.Fatalf("notes %v", notes)
	}
	h = newHarness(t)
	notes = nil
	h.b.Notice = func(pane, line string) { notes = append(notes, pane+": "+line) }
	h.b.Request(context.Background(), "p2", destructive("r2", "rm"))
	h.b.Remote(remote(t, "r2", "approve"))
	if len(notes) != 1 || !strings.Contains(notes[0], "approved") {
		t.Fatalf("team notes %v", notes)
	}
}

func TestSelfRequestWire(t *testing.T) {
	f := false
	b, err := json.Marshal(Request{RequestID: "r1", RemoteApprove: &f})
	if err != nil || !strings.Contains(string(b), `"remote_approve":false`) {
		t.Fatalf("self body %s %v", b, err)
	}
	b, _ = json.Marshal(Request{RequestID: "r1"})
	if strings.Contains(string(b), "remote_approve") {
		t.Fatalf("team body carries remote_approve: %s", b)
	}
}

func TestBridgeWaitingIsThePanesOwnOpenRequest(t *testing.T) {
	h := selfHarness(t)
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	if !h.b.Waiting("p1", "r1") || h.b.Waiting("p2", "r1") || h.b.Waiting("p1", "r9") || h.b.Waiting("p1", "") {
		t.Fatal("Waiting does not match the pane's own open request")
	}
	h.b.Remote(remote(t, "r1", "deny"))
	if h.b.Waiting("p1", "r1") {
		t.Fatal("an answered request still waits")
	}
}
