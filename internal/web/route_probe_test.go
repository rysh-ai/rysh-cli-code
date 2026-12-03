// SPDX-License-Identifier: Apache-2.0

package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/routeprobe"
)

// Design 119 SS-5: GET /api/route/probe?n= is the LAN half of the probe tag.
// It is public (the client has no LAN login yet, and security-lead 1390 RK-2:
// a tag match only picks the route, no credential goes to a LAN address for
// it), it signs only a well-formed nonce, it answers 404 when the session is
// not shared by relay, and the route key opens nothing else (RK-1).
func routeProbeRouter(t *testing.T) (*Server, *gin.Engine) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	s := &Server{creds: testCreds(t)}
	r := gin.New()
	r.Use(s.authMiddleware())
	s.registerRouteProbe(r)
	r.GET("/api/env", func(c *gin.Context) { c.String(http.StatusOK, "env") })
	return s, r
}

func TestRouteProbeSignsTheNonceWithoutALogin(t *testing.T) {
	s, r := routeProbeRouter(t)
	nonce := []byte("0123456789abcdef")
	q := "/api/route/probe?n=" + base64.RawURLEncoding.EncodeToString(nonce)
	if w := do(r, http.MethodGet, q); w.Code != http.StatusNotFound {
		t.Fatalf("probe with no session share = %d, want 404", w.Code)
	}
	key := routeprobe.NewKey()
	s.SetRouteProbe("laptop", key)
	w := do(r, http.MethodGet, q)
	if w.Code != http.StatusOK {
		t.Fatalf("probe = %d %.200s, want 200 without a login", w.Code, w.Body.String())
	}
	var body struct {
		Tag string `json:"tag"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body.Tag == "" || body.Tag != routeprobe.Tag(key, "laptop", nonce) {
		t.Errorf("tag = %q, want the key's tag over laptop and the nonce", body.Tag)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("headers %v: want no-store and no CORS", w.Header())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(base64.RawURLEncoding.EncodeToString(key))) {
		t.Error("the probe answer carries the route key")
	}
	for _, bad := range []string{"", "abc", base64.URLEncoding.EncodeToString(nonce), base64.RawURLEncoding.EncodeToString(nonce[:15]), "AAAAAAAAAAAAAAAAAAAAAA%0A"} {
		if w := do(r, http.MethodGet, "/api/route/probe?n="+bad); w.Code != http.StatusBadRequest {
			t.Errorf("probe with nonce %q = %d, want 400", bad, w.Code)
		}
	}
	// Only GET of this one path is public.
	if w := do(r, http.MethodPost, q); w.Code != http.StatusUnauthorized {
		t.Errorf("POST probe = %d, want 401", w.Code)
	}
	if w := do(r, http.MethodGet, "/api/route/probe/x?n="+base64.RawURLEncoding.EncodeToString(nonce)); w.Code != http.StatusUnauthorized {
		t.Errorf("GET under the probe path = %d, want 401", w.Code)
	}
	// RK-1: the route key is no LAN login.
	for _, hdr := range []string{"Bearer " + base64.RawURLEncoding.EncodeToString(key), "Bearer " + body.Tag} {
		req := httptest.NewRequest(http.MethodGet, "/api/env", nil)
		req.Header.Set("Authorization", hdr)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("/api/env with the route key or a tag as bearer = %d, want 401", rec.Code)
		}
	}
	// The share stops: the key is gone.
	s.SetRouteProbe("", nil)
	if w := do(r, http.MethodGet, q); w.Code != http.StatusNotFound {
		t.Errorf("probe after the share stopped = %d, want 404", w.Code)
	}
}

// SetRouteProbe keeps its own copy: a caller that wipes its key after a stop
// does not leave a zero key signing tags.
func TestSetRouteProbeCopiesTheKey(t *testing.T) {
	s, r := routeProbeRouter(t)
	key := routeprobe.NewKey()
	want := append([]byte(nil), key...)
	s.SetRouteProbe("laptop", key)
	for i := range key {
		key[i] = 0
	}
	nonce := []byte("0123456789abcdef")
	w := do(r, http.MethodGet, "/api/route/probe?n="+base64.RawURLEncoding.EncodeToString(nonce))
	if w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte(routeprobe.Tag(want, "laptop", nonce))) {
		t.Errorf("probe after the caller wiped its key = %d %.120s, want the original key's tag", w.Code, w.Body.String())
	}
}
