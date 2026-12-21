// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// MORNING-REPORT step 2: the daily report's "it is ready" goes out as the
// digest event. It names no pane, and the push carries the kind only.

var digestAlert = Alert{Event: EventDigest, Session: "work", Host: "devbox", Date: "2026-12-06", PaneName: "builder", Reason: "approval"}

func TestDigestAlertText(t *testing.T) {
	want := "rysh: daily report 2026-12-06 is ready — session work on devbox"
	if got := digestAlert.Text(); got != want {
		t.Fatalf("Text() = %q, want %q", got, want)
	}
}

func TestPushSinkDigestCarriesTheKindOnly(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		json.NewEncoder(w).Encode(map[string]string{"outcome": "ok"})
	}))
	defer srv.Close()
	st := NewSubscriptionStore(filepath.Join(t.TempDir(), "s.json"))
	st.Add(subA)
	a := digestAlert
	a.PaneID = "0123456789abcdef"
	if err := NewPushSink(st, PushConn{URL: srv.URL, APIKey: "rysh_testkey", WorkspaceID: "ws-1"}).Send(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || bodies[0]["kind"] != "digest" {
		t.Fatalf("bodies %v", bodies)
	}
	// The server refuses a digest that names a pane.
	if p, ok := bodies[0]["pane_id"]; ok && p != "" {
		t.Fatalf("a digest names pane %v", p)
	}
	raw, _ := json.Marshal(bodies[0])
	for _, leak := range []string{"2026-12-06", "devbox", `"work"`, "builder"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("body carries %q: %s", leak, raw)
		}
	}
}

// The account route (S3) answers needs_you and done only: a digest is not sent there.
func TestAccountPushSinkSkipsDigest(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		io.Copy(io.Discard, r.Body)
	}))
	defer srv.Close()
	s := NewAccountPushSink(PushConn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}, testDaemonID, NewWaits())
	if err := s.Send(context.Background(), digestAlert); err != nil {
		t.Fatalf("a digest is quiet on the account route: %v", err)
	}
	if calls != 0 {
		t.Fatalf("account route called %d time(s) for a digest", calls)
	}
}

func TestWebhookDigestEvent(t *testing.T) {
	var doc map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&doc)
	}))
	defer srv.Close()
	if err := NewWebhookSink(srv.URL).Send(context.Background(), digestAlert); err != nil {
		t.Fatal(err)
	}
	if doc["event"] != "digest" || doc["text"] != digestAlert.Text() || doc["pane"] != "" || doc["pane_name"] != "" || doc["reason"] != "" {
		t.Fatalf("webhook doc %v", doc)
	}
}
