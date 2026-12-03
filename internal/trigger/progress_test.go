// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"strings"
	"testing"
	"time"
)

func TestReplyBodyProgressAndStart(t *testing.T) {
	b := ReplyBody(Reply{Kind: KindProgress, PR: "https://github.com/acme/web/pull/9", Note: "tests written"})
	if !strings.HasPrefix(b, "rysh: progress from the agent working on this ticket.\n") {
		t.Errorf("progress body = %q", b)
	}
	if !strings.Contains(b, "PR: https://github.com/acme/web/pull/9") || !strings.Contains(b, "tests written") {
		t.Errorf("progress body lost the PR or the note: %q", b)
	}
	if got := ReplyBody(Reply{Kind: KindStart}); got != "rysh: an agent started on this ticket." {
		t.Errorf("start body = %q", got)
	}
	if got := ReplyBody(Reply{Kind: KindDone}); got != "rysh: the agent marked this ticket done." {
		t.Errorf("done body = %q", got)
	}
}

func TestCheckReplyProgressNeverMovesState(t *testing.T) {
	s := Spec{Source: SourceLinear, ReplyToken: "LINEAR_API_KEY", DoneState: "Done"}
	ref := TicketRef{Source: SourceLinear, Where: "ENG", Ref: "ENG-7"}
	if err := CheckReply(s, ref, Reply{Kind: KindProgress, State: true}); err == nil {
		t.Error("progress with --state was accepted")
	}
	if err := CheckReply(s, ref, Reply{Kind: KindStart, State: true}); err == nil {
		t.Error("a start note with a state move was accepted")
	}
	if err := CheckReply(s, ref, Reply{Kind: KindProgress, Note: "half way"}); err != nil {
		t.Errorf("plain progress refused: %v", err)
	}
	if err := CheckReply(s, ref, Reply{Kind: "bogus"}); err == nil {
		t.Error("an unknown reply kind was accepted")
	}
}

func TestSpecAckNeedsReplyToken(t *testing.T) {
	s := Spec{Source: SourceGitHubIssues, Label: "agent", Ack: true}
	if err := s.Validate(); err == nil {
		t.Error("--ack without --reply-token was accepted")
	}
	s.ReplyToken = "GH_ISSUES_TOKEN"
	if err := s.Validate(); err != nil {
		t.Errorf("--ack with a reply token refused: %v", err)
	}
}

func TestReplyLimiterPerTicket(t *testing.T) {
	var l ReplyLimiter
	t0 := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	if err := l.Allow("gh #12", t0); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := l.Allow("gh #12", t0.Add(59*time.Second)); err == nil {
		t.Error("a second post within 60 s was allowed")
	}
	if err := l.Allow("gh #13", t0.Add(time.Second)); err != nil {
		t.Errorf("another ticket was limited: %v", err)
	}
	at := t0
	for i := 2; i <= ReplyLimitPerHour; i++ {
		at = at.Add(61 * time.Second)
		if err := l.Allow("gh #12", at); err != nil {
			t.Fatalf("post %d refused: %v", i, err)
		}
	}
	at = at.Add(61 * time.Second)
	if err := l.Allow("gh #12", at); err == nil {
		t.Errorf("post %d within an hour was allowed", ReplyLimitPerHour+1)
	}
	if err := l.Allow("gh #12", t0.Add(time.Hour+time.Second)); err != nil {
		t.Errorf("an hour after the first post is still refused: %v", err)
	}
}
