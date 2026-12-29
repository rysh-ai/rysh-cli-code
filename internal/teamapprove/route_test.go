// SPDX-License-Identifier: Apache-2.0

package teamapprove

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// APPROVE-ROUTE: a team record carries the route the daemon worked out, so
// the server asks the owners first and the backup group after the wait.
func TestTeamRecordCarriesRoute(t *testing.T) {
	h := newHarness(t)
	want := &msg.ApprovalRoute{Owners: []string{"@org/api"}, Risk: msg.ApprovalRiskHigh, Backup: "leads", EscalateAfterSec: 900}
	var asked string
	h.b.Route = func(pane string, r msg.MsgApprovalRequest) *msg.ApprovalRoute {
		asked = pane + ":" + r.RequestID
		return want
	}
	h.b.Request(context.Background(), "p1", destructive("r1", "rm -rf x"))
	if len(h.api.posts) != 1 || !reflect.DeepEqual(h.api.posts[0].Route, want) || asked != "p1:r1" {
		t.Fatalf("posts = %+v (route asked for %q), want one carrying %+v", h.api.posts, asked, want)
	}
	b, err := json.Marshal(h.api.posts[0])
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(b, &body)
	route, _ := body["route"].(map[string]any)
	if route["risk"] != "high" || route["escalate_after_sec"] != float64(900) || route["backup"] != "leads" {
		t.Fatalf("wire route = %v", body["route"])
	}
}

// A self record (the user's own phone) is not routed: it goes to its owner.
func TestSelfRecordHasNoRoute(t *testing.T) {
	h := newHarness(t)
	h.policy = Policy{Trusted: true, Push: true}
	h.b.Route = func(string, msg.MsgApprovalRequest) *msg.ApprovalRoute {
		return &msg.ApprovalRoute{Risk: msg.ApprovalRiskNormal}
	}
	h.b.Request(context.Background(), "p1", destructive("r1", "rm -rf x"))
	if len(h.api.selfPosts) != 1 || h.api.selfPosts[0].Route != nil {
		t.Fatalf("self posts = %+v, want one with no route", h.api.selfPosts)
	}
}

// No route hook: the record is the one sent before APPROVE-ROUTE, with no
// route key on the wire.
func TestNoRouteHookSendsNoRoute(t *testing.T) {
	h := newHarness(t)
	h.b.Request(context.Background(), "p1", destructive("r1", "rm -rf x"))
	b, err := json.Marshal(h.api.posts[0])
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(b, &body)
	if _, ok := body["route"]; ok {
		t.Fatalf("a record with no route sends one: %s", b)
	}
}
