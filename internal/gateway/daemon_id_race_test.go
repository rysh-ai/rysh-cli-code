// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// DID-1 (company-infra, CW-C3 x1362 dev rehearsal 2026-11-25): on a fresh
// session up to five features (T1b, the hosted agent API, phone replies and
// views, the proxy ledger) ask for the daemon id at the same time. Each must
// get the one id the server minted and the rysh dir keeps: before, each
// minted its own, the last write won, and the agent API listened under an id
// nobody published to.
func TestDaemonIDConcurrentCallersMintOnce(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		time.Sleep(50 * time.Millisecond) // the server's round trip: the window the callers race in
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"daemon_id":"%032x"}`, n)
	}))
	t.Cleanup(srv.Close)
	cfg := config.UpstreamConfig{URL: srv.URL, Workspace: "ws1", APIKey: "k-test"}
	dir := t.TempDir()

	const callers = 5
	ids := make([]string, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ids[i], _ = DaemonIDMinted(context.Background(), cfg, dir, "c3", "c3")
		}(i)
	}
	close(start)
	wg.Wait()

	if calls.Load() != 1 {
		t.Errorf("server minted %d ids for one session (want 1)", calls.Load())
	}
	stored := DaemonIDFor(context.Background(), cfg, dir, "c3", "c3")
	for i, id := range ids {
		if id != stored {
			t.Errorf("caller %d got %q, the stored id is %q", i, id, stored)
		}
	}
}

// A lock per (workspace, session) file: another session's mint runs at the
// same time, not behind it.
func TestDaemonIDOtherSessionNotSerialisedBehindAMint(t *testing.T) {
	var inflight, peak atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inflight.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		select {
		case <-release:
		case <-time.After(2 * time.Second):
		}
		inflight.Add(-1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"daemon_id":"` + minted + `"}`))
	}))
	t.Cleanup(srv.Close)
	cfg := config.UpstreamConfig{URL: srv.URL, Workspace: "ws1", APIKey: "k-test"}
	dir := t.TempDir()
	var wg sync.WaitGroup
	for _, s := range []string{"a", "b"} {
		wg.Add(1)
		go func(s string) { defer wg.Done(); DaemonIDFor(context.Background(), cfg, dir, s, s) }(s)
	}
	deadline := time.Now().Add(time.Second)
	for peak.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	wg.Wait()
	if peak.Load() != 2 {
		t.Fatalf("two sessions' mints in flight at once: %d (want 2)", peak.Load())
	}
}
