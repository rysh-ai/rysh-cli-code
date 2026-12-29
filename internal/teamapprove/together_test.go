// SPDX-License-Identifier: Apache-2.0

package teamapprove

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SHARED-PANES approve together, daemon side (root out/shared-panes/DESIGN.md
// TG-1, TG-2, TG-3, TG-8, A1 S-2/S-4; security-lead-rysh-code 16161/16162).

type delivered struct {
	pane, id, decision string
	approvers          []string
}

func togetherHarness(t *testing.T) (*harness, *[]delivered) {
	h := newHarness(t)
	h.policy = Policy{Trusted: true, Team: true, Share: ShareControl, Together: true, ShareID: "share-1"}
	var got []delivered
	h.b.Deliver = func(pane, id string, approvers []string, decision string) bool {
		got = append(got, delivered{pane, id, decision, approvers})
		return true
	}
	return h, &got
}

func together(id, desc string) msg.MsgApprovalRequest {
	r := destructive(id, desc)
	r.Together = true
	return r
}

func TestSendTogetherPolicy(t *testing.T) {
	on := Policy{Trusted: true, Share: ShareControl, Together: true, ShareID: "s"}
	if !SendTogether(on) {
		t.Error("trusted together on an active control share: want together")
	}
	for name, mut := range map[string]func(*Policy){
		"untrusted config": func(p *Policy) { p.Trusted = false },
		"setting off":      func(p *Policy) { p.Together = false },
		"view share":       func(p *Policy) { p.Share = ShareView },
		"no share":         func(p *Policy) { p.Share = ShareNone },
		"no share id":      func(p *Policy) { p.ShareID = "" },
	} {
		p := on
		mut(&p)
		if SendTogether(p) {
			t.Errorf("%s: want not together", name)
		}
	}
}

// TG-1: read at the moment of the request, never cached.
func TestTogetherReadAtRequestTime(t *testing.T) {
	h, _ := togetherHarness(t)
	if !h.b.Together("p1") {
		t.Fatal("Together false while the policy says together")
	}
	h.policy.Together = false
	if h.b.Together("p1") {
		t.Error("Together still true after the setting went off")
	}
	h.policy.Together = true
	h.policy.ShareID = ""
	if h.b.Together("p1") {
		t.Error("Together true after the share ended")
	}
}

// TG-8 + A1 S-4: one share POST with the share id, the summary redacted and
// bounded like a team row; no team or self POST.
func TestShareRecordSummaryRedacted(t *testing.T) {
	h, _ := togetherHarness(t)
	h.b.Request(context.Background(), "p1", together("r1", "run deploy with sk-fake-t1b\x07now"))
	if len(h.api.shares) != 1 || len(h.api.posts) != 0 || len(h.api.selfPosts) != 0 {
		t.Fatalf("share %d team %d self %d posts, want one share post only", len(h.api.shares), len(h.api.posts), len(h.api.selfPosts))
	}
	r := h.api.shares[0]
	if r.ShareID != "share-1" || r.PaneID != "p1" || r.RequestID != "r1" || r.Kind != "tool" {
		t.Errorf("share record %+v", r)
	}
	if strings.Contains(r.Summary, "sk-fake-t1b") || strings.ContainsRune(r.Summary, '\x07') || !strings.Contains(r.Summary, "<redacted>") {
		t.Errorf("summary %q, want redacted and without control characters", r.Summary)
	}
	h.b.Redact = nil
	h.b.Request(context.Background(), "p1", together("r2", "secret-ish text"))
	if len(h.api.shares) != 2 || h.api.shares[1].Summary != "" {
		t.Errorf("no redaction known: summary %q, want none sent", h.api.shares[len(h.api.shares)-1].Summary)
	}
}

// TG-2: a together request that cannot reach the second person is denied at
// once, never left to stand on one yes.
func TestTogetherPostFailedDenies(t *testing.T) {
	for name, err := range map[string]error{
		"403":         &StatusError{Code: http.StatusForbidden},
		"404":         &StatusError{Code: http.StatusNotFound},
		"400":         &StatusError{Code: http.StatusBadRequest},
		"unreachable": io.ErrUnexpectedEOF,
	} {
		h, _ := togetherHarness(t)
		h.api.shareErr = err
		h.b.Request(context.Background(), "p1", together("r1", "x"))
		if len(h.answers) != 1 || h.answers[0] != "p1:r1:no" {
			t.Errorf("%s: local answers %v, want one deny for p1:r1", name, h.answers)
		}
	}
	h, _ := togetherHarness(t)
	h.policy.ShareID = ""
	h.b.Request(context.Background(), "p1", together("r9", "x"))
	if len(h.api.shares) != 0 || len(h.answers) != 1 || h.answers[0] != "p1:r9:no" {
		t.Errorf("together request on a pane no longer shared: shares %d answers %v, want no POST and one deny", len(h.api.shares), h.answers)
	}
}

// TG-3 + A1 S-2: the share row's answer goes to the gate by Deliver, never on
// approval.response (Respond).
func TestTogetherRemoteNotOnResponseSubject(t *testing.T) {
	h, got := togetherHarness(t)
	h.b.Request(context.Background(), "p1", together("r1", "x"))
	b, _ := json.Marshal(Answer{RequestID: "r1", Decision: "approve", ApproverIDs: []string{"u-watcher"}})
	h.b.Remote(b)
	if len(h.answers) != 0 {
		t.Errorf("a share answer was published on approval.response: %v", h.answers)
	}
	if len(*got) != 1 || (*got)[0].pane != "p1" || (*got)[0].id != "r1" || (*got)[0].decision != "approve" ||
		len((*got)[0].approvers) != 1 || (*got)[0].approvers[0] != "u-watcher" {
		t.Errorf("delivered %+v, want p1 r1 approve [u-watcher]", *got)
	}
	h.b.Remote(b)
	if len(*got) != 1 {
		t.Errorf("a repeat of the answer was delivered again: %+v", *got)
	}
}

// The local yes of a together request does not end the server row: the
// watcher still answers it. A local No does.
func TestTogetherLocalYesKeepsRowOpen(t *testing.T) {
	h, _ := togetherHarness(t)
	h.b.Request(context.Background(), "p1", together("r1", "x"))
	h.b.Local(context.Background(), msg.MsgApprovalResponse{RequestID: "r1", Decision: msg.DecisionYes})
	if len(h.api.closes) != 0 {
		t.Fatalf("the local yes closed the share row: %v", h.api.closes)
	}
	if !h.b.Waiting("p1", "r1") {
		t.Error("after the local yes the request is no longer open upstream")
	}
	h.b.Local(context.Background(), msg.MsgApprovalResponse{RequestID: "r1", Decision: msg.DecisionNo})
	if len(h.api.closes) != 1 || h.api.closes[0] != "r1:answered" {
		t.Errorf("closes %v after the local no, want r1:answered", h.api.closes)
	}
}

// A request without Together is today's: the team row, Respond on an answer.
func TestNotTogetherRequestUnchanged(t *testing.T) {
	h, got := togetherHarness(t)
	h.b.Request(context.Background(), "p1", destructive("r1", "x"))
	if len(h.api.posts) != 1 || len(h.api.shares) != 0 {
		t.Fatalf("team %d share %d posts, want the team row", len(h.api.posts), len(h.api.shares))
	}
	h.b.Remote(remote(t, "r1", "approve"))
	if len(h.answers) != 1 || len(*got) != 0 {
		t.Errorf("answers %v delivered %v, want today's Respond only", h.answers, *got)
	}
}

func TestClientPostShareRoute(t *testing.T) {
	var path, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	c := Client{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1", HTTP: srv.Client()}
	if err := c.PostShare(context.Background(), Request{ShareID: "share-1", RequestID: "r1"}); err != nil {
		t.Fatalf("PostShare: %v", err)
	}
	if path != "/api/workspaces/ws1/approvals/share" || !strings.Contains(body, `"share_id":"share-1"`) {
		t.Errorf("posted %s %s, want the share route with share_id", path, body)
	}
}

// TogetherFor is the running bridge's check, for the gate (false without one).
func TestTogetherForActiveBridge(t *testing.T) {
	SetActive(nil)
	if TogetherFor("p1") {
		t.Error("no running bridge: want not together")
	}
	h, _ := togetherHarness(t)
	SetActive(h.b)
	defer SetActive(nil)
	if !TogetherFor("p1") {
		t.Error("running bridge with a together policy: want together")
	}
}
