// SPDX-License-Identifier: Apache-2.0

package upstream

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

const (
	scShare = "11111111-2222-4333-8444-555555555555"
	scUser  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
)

func scConfig(url string) config.Config {
	var cfg config.Config
	cfg.Upstream.Enabled = true
	cfg.Upstream.URL = url
	cfg.Upstream.APIKey = "test-only-not-a-credential"
	cfg.Upstream.Workspace = "ws1"
	return cfg
}

// SC-C4 part C: the control handover goes to the server's control route with
// the user's own key; the answer names who is now in control.
func TestPostShareControl(t *testing.T) {
	var got struct {
		method, path, auth string
		body               map[string]string
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method, got.path, got.auth = r.Method, r.URL.Path, r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got.body)
		_, _ = io.WriteString(w, `{"share_id":"`+scShare+`","controller_user_id":"`+scUser+`","controller_since":"2026-11-20T05:00:00Z"}`)
	}))
	defer srv.Close()
	res, err := PostShareControl(scConfig(srv.URL), scShare, scUser)
	if err != nil {
		t.Fatal(err)
	}
	if got.method != http.MethodPost || got.path != "/api/workspaces/ws1/shares/"+scShare+"/control" ||
		got.auth != "Bearer test-only-not-a-credential" || got.body["to_user_id"] != scUser {
		t.Fatalf("request = %+v", got)
	}
	if res.ControllerUserID != scUser || res.ShareID != scShare {
		t.Fatalf("result = %+v", res)
	}
}

// The server's refusals keep their meaning for the CLI line and the desktop
// contract (bad_request / forbidden / not_found / conflict).
func TestPostShareControlMapsRefusals(t *testing.T) {
	for status, code := range map[int]string{400: "bad_request", 403: "forbidden", 404: "not_found", 409: "conflict"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":"only the sharer gives control"}`)
		}))
		_, err := PostShareControl(scConfig(srv.URL), scShare, scUser)
		srv.Close()
		var ce *ShareControlError
		if !errors.As(err, &ce) || ce.Code() != code || !strings.Contains(err.Error(), "only the sharer gives control") {
			t.Errorf("HTTP %d: %v, want code %s with the server's words", status, err, code)
		}
	}
}

func TestFetchSharePresence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/workspaces/ws1/shares/"+scShare+"/presence" {
			w.WriteHeader(404)
			return
		}
		_, _ = io.WriteString(w, `{"viewers":[{"user_id":"`+scUser+`","name":"Ada","surface":"web","following":true,"controlling":false,"typing":false}],"guests":2,"controller_user_id":"u-sharer","sharer_user_id":"u-sharer"}`)
	}))
	defer srv.Close()
	p, err := FetchSharePresence(scConfig(srv.URL), scShare)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Viewers) != 1 || p.Viewers[0].Name != "Ada" || !p.Viewers[0].Following || p.Guests != 2 || p.SharerUserID != "u-sharer" {
		t.Fatalf("presence = %+v", p)
	}
}

// Ids are path segments: anything that is not one is refused before a request.
func TestShareControlRefusesIDsThatAreNotPathSegments(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	for _, bad := range []string{"", "../x", "a/b", "a?b", "a#b"} {
		if _, err := PostShareControl(scConfig(srv.URL), bad, scUser); err == nil {
			t.Errorf("share id %q accepted", bad)
		}
		if _, err := PostShareControl(scConfig(srv.URL), scShare, bad); err == nil {
			t.Errorf("user id %q accepted", bad)
		}
		if _, err := FetchSharePresence(scConfig(srv.URL), bad); err == nil {
			t.Errorf("presence share id %q accepted", bad)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("%d request(s) sent for bad ids", hits.Load())
	}
}

// Local-only mode stops both, before any request.
func TestShareControlStopsInLocalOnlyMode(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	t.Setenv(localonly.EnvVar, "1")
	if _, err := PostShareControl(scConfig(srv.URL), scShare, scUser); err == nil {
		t.Error("control sent in local-only mode")
	}
	if _, err := FetchSharePresence(scConfig(srv.URL), scShare); err == nil {
		t.Error("presence fetched in local-only mode")
	}
	if hits.Load() != 0 {
		t.Fatalf("%d request(s) reached the server", hits.Load())
	}
}

// SC-C4 part C: the daemon learns its own user id on the server (for the
// desktop header's me_user_id) from GET /api/auth/me, reading the id only.
func TestFetchMyUserID(t *testing.T) {
	var path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"id":"`+scUser+`","email":"ada@example.test","name":"Ada"}`)
	}))
	defer srv.Close()
	id, err := FetchMyUserID(scConfig(srv.URL))
	if err != nil || id != scUser {
		t.Fatalf("id = %q, %v", id, err)
	}
	if path != "/api/auth/me" || auth != "Bearer test-only-not-a-credential" {
		t.Fatalf("request %s %q", path, auth)
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{}`) }))
	defer empty.Close()
	if _, err := FetchMyUserID(scConfig(empty.URL)); err == nil {
		t.Error("an answer without an id was accepted")
	}
	var hits atomic.Int64
	counted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer counted.Close()
	t.Setenv(localonly.EnvVar, "1")
	if _, err := FetchMyUserID(scConfig(counted.URL)); err == nil || hits.Load() != 0 {
		t.Fatalf("local-only: err=%v hits=%d", err, hits.Load())
	}
}
