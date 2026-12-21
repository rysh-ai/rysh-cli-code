// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"log/slog"
	"testing"
	"time"
)

// SC-C2 G3-2 (security-lead ledger 438): merge_approve is a human act. It
// reaches the review implementation only from a client that connected
// through the owner's own app door (private, loopback, the per-launch
// secret); a shared-door client (browser or phone behind the login, a
// tunnel, a relay) is answered owner_door_only, control mode or not.
func TestMergeApproveOnlyFromTheOwnersAppDoor(t *testing.T) {
	for _, owner := range []bool{false, true} {
		s := &Server{hub: newHub(), logger: slog.Default()}
		s.SetControl(true)
		var got []string
		s.SetReview(func(op string, _ json.RawMessage) (any, string, string) {
			got = append(got, op)
			return map[string]any{"merged": true}, "", ""
		})
		c := &wsClient{send: make(chan []byte, 2), ownerDoor: owner}
		s.handleReview(c, "merge_approve", json.RawMessage(`{"request_id":"r1","pane_id":"p1","plan_token":"t"}`))
		typ, d := reviewReply(t, c)
		if owner {
			if d["error"] != nil || len(got) != 1 || d["merged"] != true {
				t.Errorf("owner door: %s %v, implementation saw %v", typ, d, got)
			}
			continue
		}
		if typ != "merge_approve" || d["error"] != "owner_door_only" || d["request_id"] != "r1" || len(got) != 0 {
			t.Errorf("shared door: %s %v, implementation saw %v", typ, d, got)
		}
	}
}

// The new reads open in viewer mode from any door; the new writes need
// control mode, like every review write.
func TestMergeOpsModes(t *testing.T) {
	s := &Server{hub: newHub(), logger: slog.Default()}
	s.SetControl(false)
	var got []string
	s.SetReview(func(op string, _ json.RawMessage) (any, string, string) {
		got = append(got, op)
		return map[string]any{}, "", ""
	})
	c := &wsClient{send: make(chan []byte, 2)}
	for _, op := range []string{"pr_status", "pr_conflicts", "merge_plan", "merge_records"} {
		got = nil
		s.handleReview(c, op, json.RawMessage(`{"request_id":"r1","pane_id":"p1"}`))
		if _, d := reviewReply(t, c); d["error"] != nil || len(got) != 1 {
			t.Errorf("read %s in viewer mode: %v (implementation saw %v)", op, d, got)
		}
	}
	for _, op := range []string{"conflict_send", "merge_approve", "ci_send"} {
		got = nil
		s.handleReview(c, op, json.RawMessage(`{"request_id":"r1","pane_id":"p1"}`))
		if _, d := reviewReply(t, c); d["error"] != "read_only" || len(got) != 0 {
			t.Errorf("write %s in viewer mode: %v (implementation saw %v)", op, d, got)
		}
	}
}

// Every new op is routed to the review door.
func TestMergeOpsAreRoutedToTheReviewDoor(t *testing.T) {
	for _, op := range []string{"pr_status", "pr_conflicts", "conflict_send", "merge_plan", "merge_approve", "merge_records", "ci_send"} {
		if !reviewActions[op] {
			t.Errorf("%s is not routed to handleReview", op)
		}
	}
}

func TestPRChangedCarriesThePaneIDOnly(t *testing.T) {
	s := &Server{hub: newHub()}
	s.NotifyPRChanged("p1")
	select {
	case m := <-s.hub.broadcast:
		var env struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(m.data, &env); err != nil {
			t.Fatal(err)
		}
		if env.Type != "pr_changed" || len(env.Data) != 1 || env.Data["pane_id"] != "p1" {
			t.Fatalf("event = %s", m.data)
		}
	default:
		t.Fatal("no pr_changed event")
	}
}

// handleClientCommand's case list and reviewActions name the same commands.
func TestReviewActionsMatchTheDispatch(t *testing.T) {
	s := &Server{hub: newHub(), logger: slog.Default()}
	s.SetControl(true)
	for op := range reviewActions {
		var got string
		s.SetReview(func(o string, _ json.RawMessage) (any, string, string) { got = o; return map[string]any{}, "", "" })
		c := &wsClient{send: make(chan []byte, 2), ownerDoor: true}
		s.handleClientCommand(c, op, json.RawMessage(`{"request_id":"r1","pane_id":"p1"}`))
		reviewReply(t, c)
		if got != op {
			t.Errorf("%s did not reach the review door (got %q)", op, got)
		}
	}
}

// C5-REMOTE (Q1 conditions, ledger 484): merge_approve also reaches the
// review implementation from the session owner's own login issued within 12
// hours (the phone); no login, another user's login and a stale one are
// refused with their own codes, and the implementation never sees them.
func TestMergeApproveFromTheOwnersFreshLogin(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name  string
		login jwtClaims
		want  string // error code, "" = reaches the implementation
	}{
		{"fresh owner login", jwtClaims{Sub: "halil", Iat: now.Unix()}, ""},
		{"owner login 11h old", jwtClaims{Sub: "halil", Iat: now.Add(-11 * time.Hour).Unix()}, ""},
		{"no login", jwtClaims{}, "owner_door_only"},
		{"other user", jwtClaims{Sub: "mallory", Iat: now.Unix()}, "not_session_owner"},
		{"stale owner login", jwtClaims{Sub: "halil", Iat: now.Add(-13 * time.Hour).Unix()}, "stale_login"},
	} {
		s := &Server{hub: newHub(), logger: slog.Default()}
		s.SetCredentials(testCreds(t))
		s.SetControl(true)
		var got []string
		s.SetReview(func(op string, _ json.RawMessage) (any, string, string) {
			got = append(got, op)
			return map[string]any{"merged": true}, "", ""
		})
		c := &wsClient{send: make(chan []byte, 2), login: tc.login}
		s.handleReview(c, "merge_approve", json.RawMessage(`{"request_id":"r1","pane_id":"p1","plan_token":"t"}`))
		_, d := reviewReply(t, c)
		if tc.want == "" {
			if d["error"] != nil || len(got) != 1 || d["merged"] != true {
				t.Errorf("%s: %v, implementation saw %v", tc.name, d, got)
			}
			continue
		}
		if d["error"] != tc.want || d["request_id"] != "r1" || len(got) != 0 {
			t.Errorf("%s: %v, want %s, implementation saw %v", tc.name, d, tc.want, got)
		}
	}
}

// With no web login configured there is no session owner: even a fresh login
// is refused, never matched against an empty name.
func TestReviewDoorGateNeedsASessionOwner(t *testing.T) {
	now := time.Now()
	if code, _ := reviewDoorGate(false, jwtClaims{Sub: "", Iat: now.Unix()}, "", now); code == "" {
		t.Error("an empty login matched an empty owner")
	}
	if code, _ := reviewDoorGate(false, jwtClaims{Sub: "halil", Iat: now.Unix()}, "", now); code != "not_session_owner" {
		t.Errorf("no owner: %q", code)
	}
	if code, _ := reviewDoorGate(true, jwtClaims{}, "", now); code != "" {
		t.Errorf("owner door: %q", code)
	}
}

// The implementation learns the door from the server, never from the client
// (ledger 504 M-1): a client's own door/login are replaced; the owner door is
// "app" with no login, a remote approve is "login" with the verified login.
func TestMergeApproveCarriesTheServersDoor(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name      string
		ownerDoor bool
		login     jwtClaims
		door      string
		who       string
	}{
		{"owner door", true, jwtClaims{}, "app", ""},
		{"owner login", false, jwtClaims{Sub: "halil", Iat: now.Unix()}, "login", "halil"},
	} {
		s := &Server{hub: newHub(), logger: slog.Default()}
		s.SetCredentials(testCreds(t))
		s.SetControl(true)
		var seen map[string]any
		s.SetReview(func(_ string, data json.RawMessage) (any, string, string) {
			_ = json.Unmarshal(data, &seen)
			return map[string]any{"merged": true}, "", ""
		})
		c := &wsClient{send: make(chan []byte, 2), ownerDoor: tc.ownerDoor, login: tc.login}
		s.handleReview(c, "merge_approve", json.RawMessage(`{"request_id":"r1","pane_id":"p1","plan_token":"t","door":"forged","login":"mallory"}`))
		reviewReply(t, c)
		if seen["door"] != tc.door || seen["plan_token"] != "t" {
			t.Errorf("%s: implementation saw %v, want door %q", tc.name, seen, tc.door)
		}
		if who, _ := seen["login"].(string); who != tc.who {
			t.Errorf("%s: login = %q, want %q", tc.name, who, tc.who)
		}
	}
}

// Ledger 504 M-3: a share viewer (control off) and a control-share
// controller (control on, its own login, not the session owner's) are
// refused, and the implementation never sees the request.
func TestMergeApproveRefusesShareClients(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name    string
		control bool
		login   jwtClaims
		want    string
	}{
		{"share viewer", false, jwtClaims{Sub: "halil", Iat: now.Unix()}, "read_only"},
		{"control-share controller", true, jwtClaims{Sub: "share-peer", Iat: now.Unix()}, "not_session_owner"},
	} {
		s := &Server{hub: newHub(), logger: slog.Default()}
		s.SetCredentials(testCreds(t))
		s.SetControl(tc.control)
		var got []string
		s.SetReview(func(op string, _ json.RawMessage) (any, string, string) {
			got = append(got, op)
			return map[string]any{"merged": true}, "", ""
		})
		c := &wsClient{send: make(chan []byte, 2), login: tc.login}
		s.handleReview(c, "merge_approve", json.RawMessage(`{"request_id":"r1","pane_id":"p1","plan_token":"t"}`))
		if _, d := reviewReply(t, c); d["error"] != tc.want || len(got) != 0 {
			t.Errorf("%s: %v, want %s, implementation saw %v", tc.name, d, tc.want, got)
		}
	}
}
