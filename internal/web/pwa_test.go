// SPDX-License-Identifier: Apache-2.0

package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// G1b (0.2.20): the web UI installs as an app. The browser fetches the manifest and the home-screen icons without
// the login header, so /manifest.webmanifest and /icons/<name>.png are public app shell (static files, no data),
// served from the embedded web build (rysh-cli-app public/); 404 until a build that has them is embedded.
func TestPWAFilesArePublicAppShell(t *testing.T) {
	for _, p := range []string{"/manifest.webmanifest", "/icons/icon-192.png", "/icons/icon-maskable-512.png"} {
		if !isAppShell(p) {
			t.Errorf("%s needs the login header", p)
		}
	}
	for _, p := range []string{"/manifest.json", "/icons/", "/icons/../index.html", "/icons/a/b.png", "/icons/x.svg", "/api/push/key"} {
		if isAppShell(p) {
			t.Errorf("%s is app shell: too wide", p)
		}
	}
}

func TestPWAFilesServedFromTheEmbeddedBuild(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	registerPWA(r)
	w := pushDo(r, http.MethodGet, "/manifest.webmanifest", "")
	if _, err := staticFiles.ReadFile("static/manifest.webmanifest"); err == nil {
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/manifest+json") {
			t.Fatalf("manifest: %d %q", w.Code, w.Header().Get("Content-Type"))
		}
	} else if w.Code != http.StatusNotFound {
		t.Fatalf("no embedded manifest: %d, want 404", w.Code)
	}
	if w := pushDo(r, http.MethodGet, "/icons/nope.png", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing icon: %d", w.Code)
	}
	if w := pushDo(r, http.MethodGet, "/icons/..%2findex.html", ""); w.Code != http.StatusNotFound {
		t.Fatalf("traversal: %d", w.Code)
	}
}
