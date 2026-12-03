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
	"time"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// T1b (contract out/cli-core-t1b-contract.md, security-lead ledger 370):
// the daemon half of team approvals. These pin the pure parts.

func TestShouldSend(t *testing.T) {
	for name, c := range map[string]struct {
		p    Policy
		want bool
	}{
		"control share":               {Policy{Trusted: true, Team: true, Share: ShareControl}, true},
		"opt-in, unshared":            {Policy{Trusted: true, Team: true, OptIn: true}, true},
		"view-only share, no opt-in":  {Policy{Trusted: true, Team: true, Share: ShareView}, false}, // T1-2
		"unshared, no opt-in":         {Policy{Trusted: true, Team: true}, false},
		"untrusted workspace":         {Policy{Team: true, Share: ShareControl, OptIn: true}, false},
		"not a Team workspace":        {Policy{Trusted: true, Share: ShareControl, OptIn: true}, false},
		"view-only share with opt-in": {Policy{Trusted: true, Team: true, Share: ShareView, OptIn: true}, true},
	} {
		if got := ShouldSend(c.p); got != c.want {
			t.Errorf("%s: ShouldSend = %v, want %v", name, got, c.want)
		}
	}
}

func TestOnlyApproveDenyRequestsGoUpstream(t *testing.T) {
	for typ, want := range map[msg.ApprovalType]string{
		msg.ApprovalTypeDiff:        "file",
		msg.ApprovalTypeDestructive: "tool",
		msg.ApprovalTypeChoice:      "",
		msg.ApprovalTypeQuestion:    "",
	} {
		if got := Kind(typ); got != want {
			t.Errorf("Kind(%s) = %q, want %q", typ, got, want)
		}
	}
}

func TestSummaryIsRedactedAndCapped(t *testing.T) {
	redact := func(s string) string { return strings.ReplaceAll(s, "sk-secret-fake", "<redacted>") }
	if got := Summary("run rm with sk-secret-fake now", redact); strings.Contains(got, "sk-secret-fake") || !strings.Contains(got, "<redacted>") {
		t.Fatalf("summary not redacted: %q", got)
	}
	long := strings.Repeat("é", 400) // 800 bytes
	got := Summary(long, func(s string) string { return s })
	if len(got) > MaxSummary || !utf8.ValidString(got) {
		t.Fatalf("summary %d bytes, valid=%v", len(got), utf8.ValidString(got))
	}
	if got := Summary("one\nline\ttabs", func(s string) string { return s }); strings.ContainsAny(got, "\n\t") {
		t.Fatalf("summary keeps control characters: %q", got)
	}
}

// Contract §"What the daemon sends": exactly these fields, the server stamps
// who asked; https only (loopback allowed); redirects are not followed.
func TestClientPostSendsExactlyTheContractFields(t *testing.T) {
	var got map[string]any
	var path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	c := Client{URL: srv.URL, APIKey: "rysh_fake_t1b", WorkspaceID: "ws1"}
	exp := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	err := c.Post(context.Background(), Request{RequestID: "r1", DaemonID: "d1", PaneID: "p1", PaneName: "dev", Kind: "tool", Summary: "rm -rf build", ExpiresAt: exp})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/api/workspaces/ws1/approvals" || auth != "Bearer rysh_fake_t1b" {
		t.Fatalf("path %q auth set=%v", path, auth != "")
	}
	want := map[string]bool{"request_id": true, "daemon_id": true, "pane_id": true, "pane_name": true, "kind": true, "summary": true, "expires_at": true}
	for k := range got {
		if !want[k] {
			t.Errorf("extra field %q sent", k)
		}
	}
	if len(got) != len(want) || got["expires_at"] != "2026-11-20T10:00:00Z" {
		t.Fatalf("body %v", got)
	}
}

func TestClientRefusesPlainHTTPAndRedirects(t *testing.T) {
	if err := (Client{URL: "http://example.com", APIKey: "k", WorkspaceID: "ws1"}).Post(context.Background(), Request{RequestID: "r"}); err == nil {
		t.Fatal("plain http to a non-loopback host must be refused")
	}
	hits := 0
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	err := (Client{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}).Post(context.Background(), Request{RequestID: "r"})
	if err == nil || hits != 0 {
		t.Fatalf("a redirect must not be followed: err=%v hits=%d", err, hits)
	}
}

// T1-3 + contract tests 3/4: at most 20 open upstream requests; a remote
// answer counts only for an open, unexpired request, once; "approve" is a
// plain yes (never "always"); anything but approve/deny is ignored.
func TestTrackerCapsAndAnswers(t *testing.T) {
	now := time.Now()
	tr := NewTracker(func() time.Time { return now })
	for i := 0; i < MaxOpen; i++ {
		if !tr.Open(string(rune('a'+i)), now.Add(time.Minute)) {
			t.Fatalf("request %d refused under the cap", i)
		}
	}
	if tr.Open("over", now.Add(time.Minute)) {
		t.Fatalf("the %dth open request must stay local", MaxOpen+1)
	}
	resp, ok := tr.Answer(Answer{RequestID: "a", Decision: "approve", ApproverID: "u9"})
	if !ok || resp.Decision != msg.DecisionYes || resp.RequestID != "a" {
		t.Fatalf("approve: %+v %v", resp, ok)
	}
	if _, ok := tr.Answer(Answer{RequestID: "a", Decision: "deny"}); ok {
		t.Fatal("a second answer must be ignored")
	}
	if resp, ok := tr.Answer(Answer{RequestID: "b", Decision: "deny", ApproverID: "u9"}); !ok || resp.Decision != msg.DecisionNo {
		t.Fatalf("deny: %+v %v", resp, ok)
	}
	if _, ok := tr.Answer(Answer{RequestID: "c", Decision: "approve_always"}); ok {
		t.Fatal("an answer other than approve/deny must be ignored")
	}
	if _, ok := tr.Answer(Answer{RequestID: "nope", Decision: "approve"}); ok {
		t.Fatal("an answer for an unknown request must be ignored")
	}
	tr.Open("late", now.Add(-time.Second))
	if _, ok := tr.Answer(Answer{RequestID: "late", Decision: "approve"}); ok {
		t.Fatal("an answer after expiry must be ignored")
	}
	if !tr.Close("d") {
		t.Fatal("closing an open request (answered locally) must report it, so close is POSTed")
	}
	if _, ok := tr.Answer(Answer{RequestID: "d", Decision: "approve"}); ok {
		t.Fatal("a remote answer after a local one must be ignored")
	}
}
