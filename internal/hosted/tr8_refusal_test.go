// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TR-8: a design-098 402 reaches the user as limits.RefusalLine's one line,
// built from the body's fields; the server's own text is never shown.
const tr8Body = `{"upgrade_url":"/pricing?want=sandboxes","code":"limit_reached","entitlement":"sandboxes","plan":"free","limit":2,"current":2,"error":"SERVER-TEXT"}`

func tr8Server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(tr8Body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func tr8Check(t *testing.T, err error, srvURL, prefix string) {
	t.Helper()
	want := prefix + "sandboxes limit reached (2/2 on the free plan) — upgrade at " + srvURL + "/pricing?want=sandboxes"
	if err == nil || err.Error() != want {
		t.Fatalf("402 error:\n got %v\nwant %s", err, want)
	}
	if strings.Contains(err.Error(), "SERVER-TEXT") {
		t.Fatalf("server text echoed: %v", err)
	}
}

func TestPlanRefusal402IsOneLine(t *testing.T) {
	srv := tr8Server(t)
	ctx := context.Background()
	_ = ctx
	c := &Client{Conn: Conn{URL: srv.URL, APIKey: "k-secret", WorkspaceID: "ws1"}}
	_, err := c.Fork(ctx, "423b54f6fd36fa94", 1, StartOptions{}, "ssh-ed25519 AAAA pub")
	tr8Check(t, err, srv.URL, "")
}
