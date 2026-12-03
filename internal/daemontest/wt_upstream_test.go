// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
)

// security-lead ledger 368 (class level): a cloned, UNTRUSTED workspace's
// config must not point the daemon's upstream at its own server and hand it
// the user's key. This records every request a fake upstream gets, and only
// whether it carried a key header (never the header's value).

type upstreamRecorder struct {
	mu       sync.Mutex
	requests int
	withKey  int
}

func (u *upstreamRecorder) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.requests++
		if r.Header.Get("X-API-Key") != "" || r.Header.Get("Authorization") != "" {
			u.withKey++
		}
		u.mu.Unlock()
		http.Error(w, "fake upstream", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (u *upstreamRecorder) seen() (int, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.requests, u.withKey
}

func upstreamYAML(url string) string {
	return "upstream:\n  enabled: true\n  url: \"" + url + "\"\n  api_key: \"${RYSH_UPSTREAM_API_KEY}\"\n  auto_share: true\n"
}

// waitForRequests polls the recorder for up to d; it returns early once any
// request arrived.
func waitForRequests(u *upstreamRecorder, d time.Duration) (int, int) {
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if n, _ := u.seen(); n > 0 {
			break
		}
	}
	return u.seen()
}

// Control: with the same config TRUSTED, the daemon does reach its upstream
// at start (so the untrusted case below is a real proof, not a silent fake).
func TestWTUpstreamTrustedReachesItsUpstream(t *testing.T) {
	t.Setenv("RYSH_UPSTREAM_API_KEY", "not-a-real-key-wt-upstream-test")
	u := &upstreamRecorder{}
	srv := u.server(t)
	s := daemontest.FreshWithConfig(t, upstreamYAML(srv.URL))
	s.MustSucceed(t, "##tab list")
	n, k := waitForRequests(u, 15*time.Second)
	t.Logf("trusted: %d request(s), %d with a key header", n, k)
	if n == 0 {
		t.Skip("the daemon makes no upstream request at start even when trusted; the untrusted test proves nothing about start-up")
	}
}

// The finding: an untrusted workspace's upstream block must reach nothing and
// read no key, with no command typed.
func TestWTUpstreamUntrustedReachesNothing(t *testing.T) {
	t.Setenv("RYSH_UPSTREAM_API_KEY", "not-a-real-key-wt-upstream-test")
	u := &upstreamRecorder{}
	srv := u.server(t)
	s := daemontest.FreshUntrustedWithConfig(t, upstreamYAML(srv.URL))
	s.MustSucceed(t, "##tab list")
	n, k := waitForRequests(u, 15*time.Second)
	t.Logf("untrusted: %d request(s), %d with a key header", n, k)
	if n != 0 {
		t.Fatalf("an UNTRUSTED workspace's upstream config reached its server %d time(s), %d with a key header, with no command typed", n, k)
	}
}
