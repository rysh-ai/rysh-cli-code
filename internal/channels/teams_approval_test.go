// SPDX-License-Identifier: Apache-2.0

package channels

// MS-TEAMS (sprint 0.2.27): Teams approvals and message ids.
//   T1 an approval notice (OutboundKindApproval) goes out as an Adaptive Card
//      with Approve / Reject buttons; both carry one fresh 128-bit token, and
//      SendWithID reports it (SentMessage.ApprovalToken);
//   T2 a button press (a message activity with no text and a value) becomes
//      an inbound "yes"/"no" marked approval_card=true + approval_token; a
//      press with a malformed token or decision, or a foreign value, is dropped;
//   T3 SendWithID reports the Connector's activity id.
// The humanoid side (which approval a press resolves) is in
// internal/actors/channels_teams_approval_test.go.

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

var teamsTokenShape = regexp.MustCompile(`^[0-9a-f]{32}$`)

// teamsCardActions returns the text and the Action.Submit data of the single
// Adaptive Card attached to act, failing the test if there is not exactly one.
func teamsCardActions(t *testing.T, act teamsOutboundActivity) (body string, actions []map[string]any) {
	t.Helper()
	if len(act.Attachments) != 1 {
		t.Fatalf("attachments = %d, want 1 Adaptive Card", len(act.Attachments))
	}
	att := act.Attachments[0]
	if att.ContentType != "application/vnd.microsoft.card.adaptive" {
		t.Fatalf("contentType = %q, want an Adaptive Card", att.ContentType)
	}
	raw, _ := json.Marshal(att.Content)
	var card struct {
		Type string `json:"type"`
		Body []struct {
			Text string `json:"text"`
		} `json:"body"`
		Actions []struct {
			Type  string         `json:"type"`
			Title string         `json:"title"`
			Data  map[string]any `json:"data"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(raw, &card); err != nil {
		t.Fatalf("card: %v", err)
	}
	if card.Type != "AdaptiveCard" {
		t.Fatalf("card type = %q", card.Type)
	}
	var texts []string
	for _, b := range card.Body {
		texts = append(texts, b.Text)
	}
	for _, a := range card.Actions {
		if a.Type != "Action.Submit" {
			t.Fatalf("action type = %q, want Action.Submit", a.Type)
		}
		a.Data["title"] = a.Title
		actions = append(actions, a.Data)
	}
	return strings.Join(texts, "\n"), actions
}

func TestTeamsApprovalNoticeIsACardWithOneFreshToken(t *testing.T) {
	t.Chdir(t.TempDir())
	a, fake := sendableTeams(t, nil)

	sent, err := a.SendWithID(context.Background(), OutboundMessage{
		ThreadID: testTeamsConvID, Kind: OutboundKindApproval,
		Content: "[approval required] bash: make deploy",
	})
	if err != nil {
		t.Fatalf("SendWithID: %v", err)
	}
	if fake.count() != 1 {
		t.Fatalf("posted %d activities, want 1", fake.count())
	}
	body, actions := teamsCardActions(t, fake.posts[0])
	if !strings.Contains(body, "bash: make deploy") {
		t.Errorf("card body = %q, want the approval text", body)
	}
	if len(actions) != 2 {
		t.Fatalf("actions = %d, want Approve and Reject", len(actions))
	}
	tok := sent.ApprovalToken
	if !teamsTokenShape.MatchString(tok) {
		t.Fatalf("ApprovalToken = %q, want 32 lowercase hex (128-bit)", tok)
	}
	want := map[string]string{"Approve": "yes", "Reject": "no"}
	for _, d := range actions {
		title, _ := d["title"].(string)
		if d["decision"] != want[title] {
			t.Errorf("%s decision = %v, want %q", title, d["decision"], want[title])
		}
		if d["rysh_approval"] != tok {
			t.Errorf("%s token = %v, want the reported token", title, d["rysh_approval"])
		}
	}
	if sent.ID != "sent-1" {
		t.Errorf("ID = %q, want the Connector's activity id", sent.ID)
	}

	again, err := a.SendWithID(context.Background(), OutboundMessage{
		ThreadID: testTeamsConvID, Kind: OutboundKindApproval, Content: "[approval required] bash: ls",
	})
	if err != nil {
		t.Fatalf("second SendWithID: %v", err)
	}
	if again.ApprovalToken == tok || !teamsTokenShape.MatchString(again.ApprovalToken) {
		t.Errorf("second token = %q, want a fresh one", again.ApprovalToken)
	}
}

// A long approval text is not cut: the leading parts go as plain messages and
// the card carries the last part, so the buttons sit under the whole text.
func TestTeamsApprovalNoticeLongTextKeepsEveryPart(t *testing.T) {
	t.Chdir(t.TempDir())
	a, fake := sendableTeams(t, nil)
	long := strings.Repeat("line of the command\n", 400) + "TAIL-MARK"

	if _, err := a.SendWithID(context.Background(), OutboundMessage{
		ThreadID: testTeamsConvID, Kind: OutboundKindApproval, Content: long,
	}); err != nil {
		t.Fatalf("SendWithID: %v", err)
	}
	n := fake.count()
	if n < 2 {
		t.Fatalf("posted %d activities, want the text split", n)
	}
	for i := 0; i < n-1; i++ {
		if len(fake.posts[i].Attachments) != 0 {
			t.Errorf("part %d carries a card, want only the last", i)
		}
	}
	body, _ := teamsCardActions(t, fake.posts[n-1])
	if !strings.Contains(body, "TAIL-MARK") {
		t.Errorf("last card body lacks the end of the text")
	}
}

func TestTeamsSendWithIDReportsTheActivityID(t *testing.T) {
	t.Chdir(t.TempDir())
	a, fake := sendableTeams(t, func(n int) (int, string) { return 200, `{"id":"1700000000123"}` })

	sent, err := a.SendWithID(context.Background(), OutboundMessage{ThreadID: testTeamsConvID, Content: "build is green"})
	if err != nil {
		t.Fatalf("SendWithID: %v", err)
	}
	if sent.ID != "1700000000123" || sent.Channel != testTeamsConvID {
		t.Errorf("sent = %+v, want the activity id and the conversation", sent)
	}
	if sent.ApprovalToken != "" {
		t.Errorf("a plain message reported an approval token")
	}
	if len(fake.posts[0].Attachments) != 0 {
		t.Errorf("a plain message carried a card")
	}
}

const testCardToken = "0123456789abcdef0123456789abcdef"

func cardSubmitJSON(id string, value any) string {
	return activityJSON(id, "", map[string]any{"value": value})
}

func TestTeamsCardPressBecomesADecision(t *testing.T) {
	for _, decision := range []string{"yes", "no"} {
		t.Chdir(t.TempDir())
		s := newTeamsSigner(t)
		cfg := teamsCfg()
		cfg.ReplyMode = "mentions"
		a := newTestTeams(t, s, cfg)

		rec := postActivityJSON(a, cardSubmitJSON("act-card-"+decision,
			map[string]any{"rysh_approval": testCardToken, "decision": decision}), s.token(t, nil))
		if rec.Code != 200 {
			t.Fatalf("status = %d", rec.Code)
		}
		got := drainTeams(a)
		if len(got) != 1 {
			t.Fatalf("%s: inbound = %d, want 1", decision, len(got))
		}
		im := got[0]
		if im.Content != decision {
			t.Errorf("Content = %q, want %q", im.Content, decision)
		}
		if im.Metadata["approval_card"] != "true" || im.Metadata["approval_token"] != testCardToken {
			t.Errorf("metadata = %v, want approval_card=true and the token", im.Metadata)
		}
		if im.Metadata["observe_only"] == "true" {
			t.Errorf("a button press was marked observe_only")
		}
		if im.SenderID != "29:user-halil" || im.ThreadID != testTeamsConvID {
			t.Errorf("sender/thread = %q/%q", im.SenderID, im.ThreadID)
		}
	}
}

func TestTeamsCardPressMalformedIsDropped(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"token too short", map[string]any{"rysh_approval": "0123", "decision": "yes"}},
		{"token upper case", map[string]any{"rysh_approval": strings.ToUpper(testCardToken), "decision": "yes"}},
		{"token not a string", map[string]any{"rysh_approval": 7, "decision": "yes"}},
		{"decision not yes/no", map[string]any{"rysh_approval": testCardToken, "decision": "yes always"}},
		{"decision missing", map[string]any{"rysh_approval": testCardToken}},
		{"foreign card value", map[string]any{"choice": "a"}},
		{"value not an object", "yes"},
	} {
		t.Chdir(t.TempDir())
		s := newTeamsSigner(t)
		a := newTestTeams(t, s, teamsCfg())
		postActivityJSON(a, cardSubmitJSON("act-bad", tc.value), s.token(t, nil))
		if got := drainTeams(a); len(got) != 0 {
			t.Errorf("%s: forwarded %+v, want it dropped", tc.name, got)
		}
	}
}

// A typed message that also carries a value stays a typed message: only a
// press with no text is a card answer.
func TestTeamsTypedTextWithValueIsNotACardPress(t *testing.T) {
	t.Chdir(t.TempDir())
	s := newTeamsSigner(t)
	a := newTestTeams(t, s, teamsCfg())
	postActivityJSON(a, activityJSON("act-typed", "hello there", map[string]any{
		"value": map[string]any{"rysh_approval": testCardToken, "decision": "yes"},
	}), s.token(t, nil))
	got := drainTeams(a)
	if len(got) != 1 || got[0].Content != "hello there" {
		t.Fatalf("got %+v, want the typed text", got)
	}
	if got[0].Metadata["approval_card"] != "" || got[0].Metadata["approval_token"] != "" {
		t.Errorf("typed text was marked as a card press: %v", got[0].Metadata)
	}
}
