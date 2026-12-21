// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// security-lead-rysh-code 15776 MED-1: every ledger call carries the workspace
// key, so its client follows no redirect (Go keeps X-API-Key on a redirect to
// another host), takes no proxy from the environment (HTTPS_PROXY), and sends
// only over https or to a loopback http server.

func TestLedgerKeyNeverFollowsARedirectToAnotherHost(t *testing.T) {
	var reached, keyed atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
		// Presence only: no key value is read in a test.
		if r.Header.Get("X-API-Key") != "" || r.Header.Get("Authorization") != "" {
			keyed.Store(true)
		}
		_, _ = w.Write([]byte(`{"upload":true}`))
	}))
	defer other.Close()
	// Another host: the same loopback server named by "localhost".
	otherURL := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	from := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, otherURL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer from.Close()

	c := New(config.UpstreamConfig{Enabled: true, Governance: true, URL: from.URL, APIKey: "k", Workspace: "ws-1"}, "d-1", nil)
	if on := c.readHistorySetting(context.Background()); on {
		t.Error("a redirected answer was read as the setting")
	}
	if reached.Load() || keyed.Load() {
		t.Fatalf("the 307 was followed (reached %v, key carried %v)", reached.Load(), keyed.Load())
	}
}

func TestLedgerKeyClientIgnoresProxyEnvironment(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	cl := keyHTTPClient()
	kt, ok := cl.Transport.(*keyTransport)
	if !ok || kt.base == nil || kt.base.Proxy != nil {
		t.Fatal("the key client must use its own transport with Proxy nil (no HTTPS_PROXY)")
	}
	if cl.CheckRedirect == nil || cl.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("the key client must not follow redirects")
	}
}

func TestLedgerKeyClientRefusesPlainHTTPToAnotherHost(t *testing.T) {
	cl := keyHTTPClient()
	req, _ := http.NewRequest(http.MethodGet, "http://server.example/api", nil)
	if _, err := cl.Do(req); !errors.Is(err, errInsecureUpstream) {
		t.Fatalf("plain http to another host: %v, want errInsecureUpstream before any dial", err)
	}
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer ok.Close()
	resp, err := cl.Get(ok.URL)
	if err != nil {
		t.Fatalf("loopback http refused: %v", err)
	}
	_ = resp.Body.Close()
}

// 15779: registering the daemon carries the key too (Authorization and
// X-API-Key), so it uses the same client.
func TestRegisterDaemonNeverFollowsARedirectToAnotherHost(t *testing.T) {
	var reached, keyed atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
		if r.Header.Get("X-API-Key") != "" || r.Header.Get("Authorization") != "" {
			keyed.Store(true)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"daemon_id":"00000000-0000-4000-8000-000000000001"}`))
	}))
	defer other.Close()
	otherURL := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	from := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, otherURL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer from.Close()

	cfg := config.UpstreamConfig{Enabled: true, Governance: true, URL: from.URL, APIKey: "k", Workspace: "ws-1"}
	if id, err := registerDaemon(context.Background(), cfg); err == nil {
		t.Errorf("a redirected registration was accepted (id %q)", id)
	}
	if reached.Load() || keyed.Load() {
		t.Fatalf("the 307 was followed (reached %v, key carried %v)", reached.Load(), keyed.Load())
	}
}
