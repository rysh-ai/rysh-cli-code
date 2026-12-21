// SPDX-License-Identifier: Apache-2.0

package peer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// GUEST-LINK (T3-REST G5): the owner's side in rysh. "peer guest" makes a
// 24 h guest link to one thread of the connected board, lists and revokes
// links, and lists, approves or denies held guest messages. A guest message
// reaches the board (and agents) only through approve.

const (
	gtWS   = "11111111-2222-4333-8444-555555555555"
	gtRoot = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	gtID   = "99999999-8888-4777-8666-555555555555"
)

func TestGuestArgs(t *testing.T) {
	p, err := Parse([]string{"guest", "link", gtRoot, "--ttl", "1h", "--board", "ops"})
	if err != nil {
		t.Fatalf("guest link: %v", err)
	}
	if p.Verb != "guest" || p.Guest != "link" || p.Target != gtRoot || p.TTL != time.Hour || p.Board != "ops" {
		t.Fatalf("guest link parsed as %+v", p)
	}
	for _, sub := range []string{"approve", "deny", "revoke"} {
		p, err := Parse([]string{"guest", sub, gtID})
		if err != nil || p.Guest != sub || p.Target != gtID {
			t.Fatalf("guest %s: %+v %v", sub, p, err)
		}
	}
	for _, sub := range []string{"links", "held"} {
		p, err := Parse([]string{"guest", sub, "--json"})
		if err != nil || p.Guest != sub || !p.JSON {
			t.Fatalf("guest %s: %+v %v", sub, p, err)
		}
	}
	for name, args := range map[string][]string{
		"no sub":            {"guest"},
		"unknown sub":       {"guest", "open", gtRoot},
		"link not a uuid":   {"guest", "link", "root"},
		"approve no id":     {"guest", "approve"},
		"ttl over 24h":      {"guest", "link", gtRoot, "--ttl", "25h"},
		"ttl under 1m":      {"guest", "link", gtRoot, "--ttl", "30s"},
		"links takes no id": {"guest", "links", gtID},
		"ttl on approve":    {"guest", "approve", gtID, "--ttl", "1h"},
	} {
		if _, err := Parse(args); err == nil {
			t.Errorf("%s: %v accepted", name, args)
		}
	}
}

type gtCall struct{ method, path, body string }

func TestGuestClientCalls(t *testing.T) {
	var mu sync.Mutex
	var calls []gtCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		if r.Body != nil {
			buf := make([]byte, 4096)
			n, _ := r.Body.Read(buf)
			b.Write(buf[:n])
		}
		mu.Lock()
		calls = append(calls, gtCall{r.Method, r.URL.Path, b.String()})
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer gt-key-not-real" {
			t.Errorf("call without the workspace key: %s %s", r.Method, r.URL.Path)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/guest-links") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"link":{"id":"` + gtID + `","thread_id":"` + gtRoot + `","expires_at":"2026-12-09T00:00:00Z"},"token":"gt-token","url_path":"/gt#gt-token"}`))
		case strings.HasSuffix(r.URL.Path, "/guest-thread-links"):
			_, _ = w.Write([]byte(`{"links":[{"id":"` + gtID + `","board":"team","thread_id":"` + gtRoot + `","label":"","expires_at":"2026-12-09T00:00:00Z"}]}`))
		case strings.HasSuffix(r.URL.Path, "/guest-thread-messages"):
			_, _ = w.Write([]byte(`{"messages":[{"id":"` + gtID + `","link_id":"` + gtID + `","board":"team","thread_id":"` + gtRoot + `","guest_name":"Ada","text":"hi","status":"pending"}]}`))
		default:
			_, _ = w.Write([]byte(`{"message":{"id":"` + gtID + `","status":"approved"},"revoked":{"id":"` + gtID + `"}}`))
		}
	}))
	defer srv.Close()
	c := Client{Connection: Connection{Enabled: true, URL: srv.URL, Workspace: gtWS, Board: "team"}, Key: "gt-key-not-real"}
	ctx := context.Background()

	link, err := c.CreateGuestLink(ctx, gtRoot, time.Hour)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if link.ID != gtID || link.Token != "gt-token" || link.URL != srv.URL+"/gt#gt-token" || link.ExpiresAt.IsZero() {
		t.Fatalf("created link %+v", link)
	}
	links, err := c.GuestLinks(ctx)
	if err != nil || len(links) != 1 || links[0].ThreadID != gtRoot {
		t.Fatalf("links: %+v %v", links, err)
	}
	if err := c.RevokeGuestLink(ctx, gtID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	held, err := c.GuestMessages(ctx)
	if err != nil || len(held) != 1 || held[0].GuestName != "Ada" || held[0].Status != "pending" {
		t.Fatalf("held: %+v %v", held, err)
	}
	for _, approve := range []bool{true, false} {
		if err := c.DecideGuestMessage(ctx, gtID, approve); err != nil {
			t.Fatalf("decide %t: %v", approve, err)
		}
	}
	base := "/api/workspaces/" + gtWS
	want := []gtCall{
		{http.MethodPost, base + "/peer-boards/team/threads/" + gtRoot + "/guest-links", ""},
		{http.MethodGet, base + "/guest-thread-links", ""},
		{http.MethodDelete, base + "/guest-thread-links/" + gtID, ""},
		{http.MethodGet, base + "/guest-thread-messages", ""},
		{http.MethodPost, base + "/guest-thread-messages/" + gtID + "/approve", ""},
		{http.MethodPost, base + "/guest-thread-messages/" + gtID + "/deny", ""},
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != len(want) {
		t.Fatalf("calls %+v, want %d", calls, len(want))
	}
	for i, w := range want {
		if calls[i].method != w.method || calls[i].path != w.path {
			t.Errorf("call %d = %s %s, want %s %s", i, calls[i].method, calls[i].path, w.method, w.path)
		}
	}
	var body map[string]any
	if json.Unmarshal([]byte(calls[0].body), &body) != nil || body["ttl_seconds"] != float64(3600) {
		t.Errorf("create body %q, want ttl_seconds 3600", calls[0].body)
	}

	// Ids that are not canonical UUIDs never leave the machine.
	n := len(calls)
	mu.Unlock()
	_, e1 := c.CreateGuestLink(ctx, "../x", time.Hour)
	e2 := c.RevokeGuestLink(ctx, "x/../y")
	e3 := c.DecideGuestMessage(ctx, "a?b", true)
	mu.Lock()
	if e1 == nil || e2 == nil || e3 == nil || len(calls) != n {
		t.Fatalf("bad ids: %v %v %v, calls %d -> %d", e1, e2, e3, n, len(calls))
	}
}

// A guest's name and text are remote data: no terminal control reaches a pane.
func TestFormatGuestMessageIsInert(t *testing.T) {
	line := FormatGuestMessage(GuestMessage{ID: gtID, GuestName: "Ada\x1b[31m", Text: "hi\x1b]0;owned\x07 there", Status: "pending", ThreadID: gtRoot})
	if strings.ContainsAny(line, "\x1b\x07") {
		t.Fatalf("control characters reached the pane: %q", line)
	}
	for _, want := range []string{gtID, "Ada", "hi", "pending"} {
		if !strings.Contains(line, want) {
			t.Errorf("line %q lacks %q", line, want)
		}
	}
}
