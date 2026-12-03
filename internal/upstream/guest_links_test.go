// SPDX-License-Identifier: Apache-2.0

package upstream

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// CW-N1 (out/cw-n1-design.md A.1): an artifact link is created on the share's
// guest-link route with artifact_name, and revoked by id. Synthetic token only.

const fakeGuestToken = "fake-guest-token-for-tests-only"

func TestCreateArtifactLink(t *testing.T) {
	var got struct {
		method, path, auth string
		body               map[string]any
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method, got.path, got.auth = r.Method, r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got.body)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"link":{"id":"l-1","expires_at":"2026-11-27T15:00:00Z"},"token":"` + fakeGuestToken + `","url_path":"/ga#` + fakeGuestToken + `"}`))
	}))
	defer srv.Close()
	cfg := scConfig(srv.URL)
	link, err := CreateArtifactLink(cfg, scShare, "a.html", "Q4", time.Hour)
	if err != nil || link.LinkID != "l-1" || link.Token != fakeGuestToken || !link.ExpiresAt.Equal(time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("link = %+v, %v", link, err)
	}
	if got.method != http.MethodPost || got.path != "/api/workspaces/ws1/shares/"+scShare+"/guest-links" || got.auth != "Bearer test-only-not-a-credential" {
		t.Fatalf("request = %s %s", got.method, got.path)
	}
	if got.body["artifact_name"] != "a.html" || got.body["ttl_seconds"] != float64(3600) || got.body["label"] != "Q4" {
		t.Fatalf("body = %v", got.body)
	}
	if u := ArtifactPageURL(cfg, link.Token); u != srv.URL+"/ga#"+fakeGuestToken {
		t.Fatalf("page url = %q", u)
	}
}

func TestCreateArtifactLinkRefusals(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		code   string
		words  string
	}{
		{http.StatusForbidden, `{"error":"admin only"}`, "forbidden", "owner or admin"},
		{http.StatusNotFound, `{"error":"guest links are off"}`, "not_found", "guest links are off"},
		{http.StatusOK, `{"link":{"id":"l-1"}}`, "error", "HTTP 200"},
		{http.StatusCreated, `{"link":{"id":"l-1","expires_at":"2026-11-27T15:00:00Z"}}`, "", "no link"},
		{http.StatusFound, ``, "error", "HTTP 302"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.status == http.StatusFound {
				w.Header().Set("Location", "https://elsewhere.invalid/")
			}
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		_, err := CreateArtifactLink(scConfig(srv.URL), scShare, "a.html", "", time.Hour)
		srv.Close()
		var le *ArtifactLinkError
		if err == nil || !strings.Contains(err.Error(), c.words) || (c.code != "" && (!errors.As(err, &le) || le.Code() != c.code)) {
			t.Fatalf("status %d: %v", c.status, err)
		}
		if strings.Contains(err.Error(), fakeGuestToken) {
			t.Fatal("an error carries the token")
		}
	}
	if _, err := CreateArtifactLink(scConfig("http://127.0.0.1:1"), "../x", "a.html", "", time.Hour); err == nil {
		t.Fatal("a path share id was sent")
	}
}

func TestDeleteGuestLink(t *testing.T) {
	var method, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := DeleteGuestLink(scConfig(srv.URL), "l-1"); err != nil || method != http.MethodDelete || path != "/api/workspaces/ws1/guest-links/l-1" {
		t.Fatalf("revoke %s %s: %v", method, path, err)
	}
	if err := DeleteGuestLink(scConfig(srv.URL), "a/b"); err == nil {
		t.Fatal("a path link id was sent")
	}
}
