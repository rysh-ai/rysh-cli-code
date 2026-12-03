// SPDX-License-Identifier: Apache-2.0

package courier

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const ocFakePassword = "fake-oc-password-not-real"

func ocServer(t *testing.T, status int, delivery string, seen *map[string]any, auth *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/session/ses_1/prompt" {
			http.Error(w, "wrong route "+r.Method+" "+r.URL.Path, http.StatusNotFound)
			return
		}
		*auth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, seen)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"data":{"id":"in_1","delivery":"`+delivery+`"}}`)
	}))
}

func TestSendOpenCodeSteerPostsTheDocumentedSteer(t *testing.T) {
	var seen map[string]any
	var auth string
	srv := ocServer(t, http.StatusOK, "steer", &seen, &auth)
	defer srv.Close()
	if err := SendOpenCodeSteer(context.Background(), srv.URL, "ses_1", ocFakePassword, "hello mid-turn"); err != nil {
		t.Fatalf("steer: %v", err)
	}
	if len(seen) != 2 || seen["text"] != "hello mid-turn" || seen["delivery"] != "steer" {
		t.Fatalf("body = %v, want exactly text + delivery=steer", seen)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("opencode:"+ocFakePassword))
	if auth != want {
		t.Fatalf("auth header missing or wrong")
	}
}

func TestSendOpenCodeSteerFailsClosed(t *testing.T) {
	var seen map[string]any
	var auth string
	for _, tc := range []struct {
		name     string
		status   int
		delivery string
	}{
		{"taken as a queue, not a steer", http.StatusOK, "queue"},
		{"conflict", http.StatusConflict, "steer"},
		{"unauthorized", http.StatusUnauthorized, "steer"},
	} {
		srv := ocServer(t, tc.status, tc.delivery, &seen, &auth)
		err := SendOpenCodeSteer(context.Background(), srv.URL, "ses_1", ocFakePassword, "x")
		srv.Close()
		if err == nil {
			t.Fatalf("%s: want an error", tc.name)
		}
		if strings.Contains(err.Error(), ocFakePassword) {
			t.Fatalf("%s: the password is in the error: %v", tc.name, err)
		}
	}
}

func TestSendOpenCodeSteerIsLoopbackOnly(t *testing.T) {
	for _, server := range []string{"http://example.com:4096", "http://10.0.0.5:4096", "https://rysh.ai", "http://localhost.evil.com:1", "file:///tmp/x", "http://user@127.0.0.1@evil.com/"} {
		err := SendOpenCodeSteer(context.Background(), server, "ses_1", ocFakePassword, "x")
		if err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Fatalf("%s: want a loopback refusal before dialling, got %v", server, err)
		}
	}
	for _, bad := range []string{"", "../x", "ses_1/../../y", "a b"} {
		if err := SendOpenCodeSteer(context.Background(), "http://127.0.0.1:1", bad, "", "x"); err == nil {
			t.Fatalf("session %q: want a refusal", bad)
		}
	}
}

func TestPlanOpenCodeSteer(t *testing.T) {
	oc := map[string]string{MetaOpenCodeServer: "http://127.0.0.1:4096", MetaOpenCodeSession: "ses_1"}
	r, err := Plan(Target{PaneID: "p", Program: "opencode", PGID: 9, Meta: oc}, func(string) bool { return false })
	if err != nil || r.Adapter != RouteOpenCodeSteer || r.Address != "http://127.0.0.1:4096|ses_1" {
		t.Fatalf("stamped opencode: %+v %v", r, err)
	}
	// Without both stamps nothing changes: the pane is still "no inbox yet".
	for _, m := range []map[string]string{
		{MetaOpenCodeServer: "http://127.0.0.1:4096"},
		{MetaOpenCodeSession: "ses_1"},
		nil,
	} {
		if r, err := Plan(Target{PaneID: "p", Program: "opencode", PGID: 9, Meta: m}, func(string) bool { return false }); err == nil {
			t.Fatalf("half-stamped opencode %v planned %+v", m, r)
		}
	}
	// The stamps alone never make another program an opencode.
	if r, err := Plan(Target{PaneID: "p", Program: "vim", PGID: 9, Meta: oc}, func(string) bool { return false }); err == nil {
		t.Fatalf("vim with opencode stamps planned %+v", r)
	}
	// A non-loopback stamp is refused at planning, for good.
	bad := map[string]string{MetaOpenCodeServer: "http://example.com:4096", MetaOpenCodeSession: "ses_1"}
	if _, err := Plan(Target{PaneID: "p", Program: "opencode", PGID: 9, Meta: bad}, func(string) bool { return false }); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback stamp: %v", err)
	}
	// A claude inbox still wins over everything (order unchanged).
	if r, _ := Plan(Target{PaneID: "p", Program: "2.1.296", PGID: 42}, func(p string) bool { return p == "/tmp/cc-socks/42.sock" }); r.Adapter != RouteClaudeInbox {
		t.Fatalf("claude route changed: %+v", r)
	}
}

// N3-CX part 1: rysh always launches its server with a password, so a stamp
// with no live rysh-owned server behind it (after a restart, or a stopped
// server whose port another process took) is never sent the message.
func TestSendOpenCodeSteerRefusesWithoutAPassword(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer srv.Close()
	if err := SendOpenCodeSteer(context.Background(), srv.URL, "ses_1", "", "hello"); err == nil || hit {
		t.Fatalf("err=%v hit=%v: want a refusal before any request", err, hit)
	}
}
