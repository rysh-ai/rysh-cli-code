// SPDX-License-Identifier: Apache-2.0

package web

import (
	"net/http"
	"strings"
	"testing"
)

// G1b bundle read-back: with the renderer that carries the install files
// embedded, a login-gated server hands the manifest and an icon to a request
// with no token (the browser fetches them before any login), with the right
// types; a data route stays gated.
func TestG1bEmbeddedInstallFilesServedWithoutLogin(t *testing.T) {
	if _, err := staticFiles.ReadFile("static/manifest.webmanifest"); err != nil {
		t.Skip("this tree embeds a renderer without the install files")
	}
	r, _ := loginRouter(t)
	registerPWA(r)

	w := pushDo(r, http.MethodGet, "/manifest.webmanifest", "")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/manifest+json") {
		t.Fatalf("manifest without a token: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	w = pushDo(r, http.MethodGet, "/icons/icon-192.png", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || w.Body.Len() == 0 {
		t.Fatalf("icon without a token: %d %q (%d bytes)", w.Code, w.Header().Get("Content-Type"), w.Body.Len())
	}
	if w := pushDo(r, http.MethodGet, "/api/env", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("a data route without a token: %d, want 401", w.Code)
	}
}
