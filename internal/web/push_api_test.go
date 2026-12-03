// SPDX-License-Identifier: Apache-2.0

package web

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// W5 (rysh W-G1): the web UI turns "agent needs you" notifications on for this browser. The daemon gives the
// browser the server's VAPID key and keeps the resulting push subscription on this machine (the push sink
// sends to it). No bridge (notify.needs_you.push unset): 404, and /api/env says push is unavailable.

type fakePush struct {
	added   []string
	removed []string
	keyErr  error
}

func (f *fakePush) PublicKey(context.Context) (string, error) { return "BPUB", f.keyErr }
func (f *fakePush) Subscribe(endpoint, p256dh, auth string) error {
	if !strings.HasPrefix(endpoint, "https://fcm.googleapis.com/") || p256dh == "" || auth == "" {
		return errors.New("push: the endpoint is not a browser push service")
	}
	f.added = append(f.added, endpoint)
	return nil
}
func (f *fakePush) Unsubscribe(endpoint string) error {
	f.removed = append(f.removed, endpoint)
	return nil
}

func pushEngine(s *Server) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	s.registerPushAPI(r)
	return r
}

func pushDo(r http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestPushAPIKeySubscribeUnsubscribe(t *testing.T) {
	f := &fakePush{}
	s := &Server{}
	s.SetPush(f)
	r := pushEngine(s)
	if w := pushDo(r, http.MethodGet, "/api/push/key", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"public_key":"BPUB"`) {
		t.Fatalf("key: %d %s", w.Code, w.Body)
	}
	sub := `{"endpoint":"https://fcm.googleapis.com/fcm/send/a","keys":{"p256dh":"BK","auth":"AU"}}`
	if w := pushDo(r, http.MethodPost, "/api/push/subscribe", sub); w.Code != http.StatusNoContent {
		t.Fatalf("subscribe: %d %s", w.Code, w.Body)
	}
	if w := pushDo(r, http.MethodPost, "/api/push/unsubscribe", `{"endpoint":"https://fcm.googleapis.com/fcm/send/a"}`); w.Code != http.StatusNoContent {
		t.Fatalf("unsubscribe: %d", w.Code)
	}
	if len(f.added) != 1 || len(f.removed) != 1 {
		t.Fatalf("added %v removed %v", f.added, f.removed)
	}
}

func TestPushAPIRefusesBadSubscription(t *testing.T) {
	f := &fakePush{}
	s := &Server{}
	s.SetPush(f)
	r := pushEngine(s)
	for _, body := range []string{`not json`, `{"endpoint":"https://evil.example/x","keys":{"p256dh":"B","auth":"A"}}`, `{"endpoint":"https://fcm.googleapis.com/x"}`} {
		if w := pushDo(r, http.MethodPost, "/api/push/subscribe", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", body, w.Code)
		}
	}
}

func TestPushAPIKeyErrorIs502WithoutDetail(t *testing.T) {
	s := &Server{}
	s.SetPush(&fakePush{keyErr: errors.New("upstream said 401 for key rysh_secret")})
	w := pushDo(pushEngine(s), http.MethodGet, "/api/push/key", "")
	if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "rysh_secret") {
		t.Fatalf("key error: %d %s", w.Code, w.Body)
	}
}

func TestPushAPIOffIs404(t *testing.T) {
	r := pushEngine(&Server{})
	for _, c := range []struct{ m, p string }{{http.MethodGet, "/api/push/key"}, {http.MethodPost, "/api/push/subscribe"}, {http.MethodPost, "/api/push/unsubscribe"}} {
		if w := pushDo(r, c.m, c.p, `{}`); w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404", c.m, c.p, w.Code)
		}
	}
	if (&Server{}).pushAvailable() {
		t.Fatal("pushAvailable with no bridge")
	}
}

// cli-core review: bounded body and fields, so ten huge entries cannot bloat the subscription file.
func TestPushAPIBoundsTheSubscription(t *testing.T) {
	f := &fakePush{}
	s := &Server{}
	s.SetPush(f)
	r := pushEngine(s)
	long := "https://fcm.googleapis.com/" + strings.Repeat("a", 2100)
	for name, body := range map[string]string{
		"endpoint > 2048": `{"endpoint":"` + long + `","keys":{"p256dh":"B","auth":"A"}}`,
		"p256dh > 128":    `{"endpoint":"https://fcm.googleapis.com/x","keys":{"p256dh":"` + strings.Repeat("B", 129) + `","auth":"A"}}`,
		"auth > 64":       `{"endpoint":"https://fcm.googleapis.com/x","keys":{"p256dh":"B","auth":"` + strings.Repeat("A", 65) + `"}}`,
		"body > 8 KiB":    `{"endpoint":"https://fcm.googleapis.com/x","keys":{"p256dh":"B","auth":"A"},"pad":"` + strings.Repeat("x", 9000) + `"}`,
	} {
		if w := pushDo(r, http.MethodPost, "/api/push/subscribe", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, w.Code)
		}
	}
	if len(f.added) != 0 {
		t.Fatalf("stored %v", f.added)
	}
}

// /sw.js: the browser fetches the service worker without the login header, so it is part of the public app
// shell (a static file, no data). Served from the embedded web build (rysh-cli-app public/sw.js); 404 until a
// web build that has it is embedded.
func TestServiceWorkerIsPublicAppShell(t *testing.T) {
	if !isAppShell("/sw.js") {
		t.Fatal("/sw.js needs the login header")
	}
	if isAppShell("/sw.json") || isAppShell("/api/push/key") {
		t.Fatal("app shell too wide")
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/sw.js", serveServiceWorker)
	w := pushDo(r, http.MethodGet, "/sw.js", "")
	if _, err := staticFiles.ReadFile("static/sw.js"); err == nil {
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
			t.Fatalf("sw.js: %d %q", w.Code, w.Header().Get("Content-Type"))
		}
	} else if w.Code != http.StatusNotFound {
		t.Fatalf("no embedded sw.js: %d, want 404", w.Code)
	}
}
