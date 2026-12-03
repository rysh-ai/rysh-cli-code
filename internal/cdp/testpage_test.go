// SPDX-License-Identifier: Apache-2.0

package cdp

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// servePage serves html at a loopback http URL for the test's lifetime.
// Live browser tests use it because rysh browsers open http(s) pages only
// (design 120 B-1): data: and file: test pages are refused.
func servePage(t *testing.T, html string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/"
}
