// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// E7-SRCH SR-2: every ##search an in-daemon agent runs names the agent's own
// pane as its caller, so the daemon's search: policy applies to it.
func TestScopeAgentSearchCommand(t *testing.T) {
	for _, c := range []struct{ body, caller, want string }{
		{"search needle --all-sessions", "p1", "search --agent p1 needle --all-sessions"},
		{"search --agent other needle", "p1", "search --agent p1 needle"},
		{"search needle --agent other --agent=other2", "p1", "search --agent p1 needle"},
		{"search needle --agent", "p1", "search --agent p1 needle"},
		{"search needle", "", "search --agent none needle"},
		{"search   needle  in  p2", "p1", "search --agent p1 needle in p2"},
		{"tab list", "p1", "tab list"},
		{"searchx needle", "p1", "searchx needle"},
		{"#search needle", "p1", "#search needle"},
		{"", "p1", ""},
	} {
		if got := ScopeAgentSearchCommand(c.body, c.caller); got != c.want {
			t.Errorf("ScopeAgentSearchCommand(%q, %q) = %q, want %q", c.body, c.caller, got, c.want)
		}
	}
}

func TestRyshCommandSearchRunsAsTheAgentsOwnPane(t *testing.T) {
	nc := newTestNATS(t)
	wsSub, err := nc.SubscribeSync(msg.T("ws", "sess1", "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	tool := NewRyshCommandTool(nc, "sess1", "pane1")
	// pane_id is the agent's choice; the search's caller is not.
	params, _ := json.Marshal(RyshCommandParams{Command: "##search needle --all-sessions --agent pane9", PaneID: "pane9"})
	if _, err := tool.Execute(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	received, err := wsSub.NextMsg(2 * time.Second)
	if err != nil {
		t.Fatalf("nothing published: %v", err)
	}
	var env msg.NATSEnvelope
	_ = json.Unmarshal(received.Data, &env)
	var submit msg.MsgSubmitInput
	_ = json.Unmarshal(env.Payload, &submit)
	if submit.Text != "##search --agent pane1 needle --all-sessions" {
		t.Fatalf("Text = %q, want the agent's own pane as the search caller", submit.Text)
	}
}

// SR-2b: an agent driven by an outside contact marks its search, so the daemon
// gives it its own pane at most even when its pane is unknown or it has none.
func TestScopeContactSearchCommand(t *testing.T) {
	for _, c := range []struct{ body, caller, want string }{
		{"search needle --all-sessions", "p1", "search --agent p1 --contact needle --all-sessions"},
		{"search needle", "", "search --agent none --contact needle"},
		{"search --agent p2 --contact needle", "p1", "search --agent p1 --contact needle"},
		{"tab list", "p1", "tab list"},
	} {
		if got := ScopeContactSearchCommand(c.body, c.caller); got != c.want {
			t.Errorf("ScopeContactSearchCommand(%q, %q) = %q, want %q", c.body, c.caller, got, c.want)
		}
	}
}

func TestContactRyshCommandSearchCarriesTheContactMarker(t *testing.T) {
	nc := newTestNATS(t)
	wsSub, err := nc.SubscribeSync(msg.T("ws", "sess1", "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	// no default pane: the humanoid names one, the search still runs as a contact's
	tool := NewRyshCommandTool(nc, "sess1", "").ForContact()
	params, _ := json.Marshal(RyshCommandParams{Command: "##search needle --session other", PaneID: "pane9"})
	if _, err := tool.Execute(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	received, err := wsSub.NextMsg(2 * time.Second)
	if err != nil {
		t.Fatalf("nothing published: %v", err)
	}
	var env msg.NATSEnvelope
	_ = json.Unmarshal(received.Data, &env)
	var submit msg.MsgSubmitInput
	_ = json.Unmarshal(env.Payload, &submit)
	if submit.Text != "##search --agent none --contact needle --session other" {
		t.Fatalf("Text = %q, want the contact marker on the search", submit.Text)
	}
}
