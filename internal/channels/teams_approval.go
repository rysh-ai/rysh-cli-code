// SPDX-License-Identifier: Apache-2.0

package channels

// Teams approval cards (channels, MS-TEAMS, sprint 0.2.27).
//
// A held tool approval's notice (OutboundKindApproval) goes out as an
// Adaptive Card with Approve and Reject buttons. Both buttons carry one token,
// fresh from crypto/rand per notice (128 bits), which SendWithID reports so
// the humanoid can tie a press to exactly that approval. A press arrives as a
// message activity with no text and the button's data as its value; it is
// forwarded as "yes" / "no" marked approval_card=true + approval_token. The
// activity is already authenticated (teams_auth.go) and carries the presser's
// Teams id as From, so the humanoid can require the owner who was asked.
//
// A press is recognized only when the text is empty, the value is a JSON
// object, the token is exactly 32 lowercase hex and the decision is "yes" or
// "no"; anything else is not a press (a typed message stays a typed message,
// a malformed press is dropped as an empty message).

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
)

// teamsApprovalTokenShape is the only token form a press may carry.
var teamsApprovalTokenShape = regexp.MustCompile(`^[0-9a-f]{32}$`)

// newTeamsApprovalToken returns a fresh 128-bit token as lowercase hex.
func newTeamsApprovalToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Same stance as email's notice id (E5): a guessable token would let
		// a forged press decide, so never fall back to a weaker source.
		panic("teams: crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// teamsApprovalData is the Action.Submit data on both buttons.
type teamsApprovalData struct {
	Token    string `json:"rysh_approval"`
	Decision string `json:"decision"`
}

// teamsApprovalActivity renders text as an Adaptive Card with Approve and
// Reject buttons carrying token.
func teamsApprovalActivity(text, token string) teamsOutboundActivity {
	button := func(title, decision string) map[string]any {
		return map[string]any{
			"type":  "Action.Submit",
			"title": title,
			"data":  teamsApprovalData{Token: token, Decision: decision},
		}
	}
	card := map[string]any{
		"type":    "AdaptiveCard",
		"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
		"version": "1.4",
		"body": []map[string]any{
			{"type": "TextBlock", "text": text, "wrap": true},
		},
		"actions": []map[string]any{
			button("Approve", "yes"),
			button("Reject", "no"),
		},
	}
	return teamsOutboundActivity{
		Type: "message",
		Attachments: []teamsAttachment{{
			ContentType: "application/vnd.microsoft.card.adaptive",
			Content:     card,
		}},
	}
}

// teamsCardPress reads an approval-card press from act: ok=false when the
// activity is not one (typed text, no value, a foreign or malformed value).
func teamsCardPress(act teamsActivity) (press struct{ token, decision string }, ok bool) {
	if strings.TrimSpace(act.Text) != "" || len(act.Value) == 0 {
		return press, false
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(act.Value, &raw) != nil {
		return press, false
	}
	var token, decision string
	if json.Unmarshal(raw["rysh_approval"], &token) != nil || json.Unmarshal(raw["decision"], &decision) != nil {
		return press, false
	}
	if !teamsApprovalTokenShape.MatchString(token) || (decision != "yes" && decision != "no") {
		return press, false
	}
	press.token, press.decision = token, decision
	return press, true
}
