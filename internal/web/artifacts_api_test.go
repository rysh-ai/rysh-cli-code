// SPDX-License-Identifier: Apache-2.0

package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// E7-ART: GET /api/panes/:id/artifacts[/:name] answers JSON only, with nosniff
// and a default-src 'none' CSP — never text/html from the daemon's origin —
// behind the login gate; and ##artifact open is relayed to clients as
// artifact_open.

type fakeArtifactCall struct{ op, pane, name string }

func artifactTestRouter(t *testing.T, creds *Credentials) (*gin.Engine, *[]fakeArtifactCall) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	s := &Server{creds: creds}
	var calls []fakeArtifactCall
	s.SetArtifactReader(func(op, paneID, name string) (any, string, string) {
		calls = append(calls, fakeArtifactCall{op, paneID, name})
		switch {
		case op == "list":
			return map[string]any{"artifacts": []map[string]any{{"name": "a.html", "size": 3, "mtime": "2026-11-22T17:05:00Z"}}}, "", ""
		case name == "missing.html":
			return nil, "not_found", "no such artifact"
		default:
			return map[string]any{"name": name, "size": 7, "html": "<b>x</b>"}, "", ""
		}
	})
	r := gin.New()
	r.Use(s.authMiddleware())
	s.registerArtifactAPI(r)
	return r, &calls
}

func assertArtifactHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := w.Header().Get("Content-Security-Policy"); got != "default-src 'none'; frame-ancestors 'none'" {
		t.Errorf("Content-Security-Policy = %q", got)
	}
}

// openArtifactRouter mounts the routes without the login gate, for the handler
// tests; TestArtifactAPIRequiresAuth covers the gate.
func openArtifactRouter(t *testing.T) (*gin.Engine, *[]fakeArtifactCall) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	s := &Server{}
	var calls []fakeArtifactCall
	s.SetArtifactReader(func(op, paneID, name string) (any, string, string) {
		calls = append(calls, fakeArtifactCall{op, paneID, name})
		switch {
		case op == "list":
			return map[string]any{"artifacts": []map[string]any{{"name": "a.html", "size": 3, "mtime": "2026-11-22T17:05:00Z"}}}, "", ""
		case name == "missing.html":
			return nil, "not_found", "no such artifact"
		default:
			return map[string]any{"name": name, "size": 7, "html": "<b>x</b>"}, "", ""
		}
	})
	r := gin.New()
	s.registerArtifactAPI(r)
	return r, &calls
}

func TestArtifactAPIHeadersAndShapes(t *testing.T) {
	r, calls := openArtifactRouter(t)

	w := do(r, http.MethodGet, "/api/panes/pane-1/artifacts")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"artifacts"`) {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	assertArtifactHeaders(t, w)

	w = do(r, http.MethodGet, "/api/panes/pane-1/artifacts/chart.html")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"html"`) || !strings.Contains(w.Body.String(), `"name":"chart.html"`) {
		t.Fatalf("read: %d %s", w.Code, w.Body.String())
	}
	assertArtifactHeaders(t, w)

	if len(*calls) != 2 || (*calls)[0] != (fakeArtifactCall{"list", "pane-1", ""}) || (*calls)[1] != (fakeArtifactCall{"read", "pane-1", "chart.html"}) {
		t.Errorf("reader calls = %+v", *calls)
	}
}

func TestArtifactAPIBadName(t *testing.T) {
	r, calls := openArtifactRouter(t)
	for _, p := range []string{"A.html", "x.htm", "..html", "-a.html", strings.Repeat("a", 81) + ".html", "a%2Fb.html", "%2E%2E"} {
		w := do(r, http.MethodGet, "/api/panes/pane-1/artifacts/"+p)
		if w.Code != http.StatusBadRequest && w.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 400/404", p, w.Code)
		}
		if strings.Contains(w.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s: served as %s", p, w.Header().Get("Content-Type"))
		}
	}
	if w := do(r, http.MethodGet, "/api/panes/pane-1/artifacts/A.html"); w.Code != http.StatusBadRequest {
		t.Errorf("A.html: %d, want 400", w.Code)
	} else {
		assertArtifactHeaders(t, w)
	}
	if w := do(r, http.MethodGet, "/api/panes/bad%20pane/artifacts"); w.Code != http.StatusBadRequest {
		t.Errorf("bad pane id: %d, want 400", w.Code)
	}
	if len(*calls) != 0 {
		t.Errorf("a refused name reached the reader: %+v", *calls)
	}
	w := do(r, http.MethodGet, "/api/panes/pane-1/artifacts/missing.html")
	if w.Code != http.StatusNotFound {
		t.Errorf("missing: %d, want 404", w.Code)
	}
	assertArtifactHeaders(t, w)
}

func TestArtifactAPIRequiresAuth(t *testing.T) {
	r, calls := artifactTestRouter(t, testCreds(t))
	for _, p := range []string{"/api/panes/pane-1/artifacts", "/api/panes/pane-1/artifacts/a.html", "/api/panes/pane-1/artifacts/a.html?token=secret"} {
		if w := do(r, http.MethodGet, p); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without a login = %d, want 401", p, w.Code)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("an unauthenticated request reached the reader: %+v", *calls)
	}
}

func TestArtifactOpenRelayed(t *testing.T) {
	s, c, _ := shareServer(t, false)
	s.subscribeArtifactOpen()
	if s.artifactOpenSub == nil {
		t.Fatal("artifact open not subscribed")
	}
	_ = s.nc.Flush()
	// A bad name is dropped by the relay too.
	if err := s.pub.Send(msg.T("pane", "pane-1", "artifact", "open"), &msg.MsgArtifactOpen{PaneID: "pane-1", Name: "../x.html"}); err != nil {
		t.Fatal(err)
	}
	if err := s.pub.Send(msg.T("pane", "pane-1", "artifact", "open"), &msg.MsgArtifactOpen{PaneID: "pane-1", Name: "chart.html"}); err != nil {
		t.Fatal(err)
	}
	f := nextShareFrame(t, c, "artifact_open")
	if f.Data["pane_id"] != "pane-1" || f.Data["name"] != "chart.html" || len(f.Data) != 2 {
		t.Fatalf("frame = %+v", f)
	}
}
