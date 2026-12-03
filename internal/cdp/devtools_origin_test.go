// SPDX-License-Identifier: Apache-2.0

package cdp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Design 120 B-2 (security-lead ledger 1033): the DevTools endpoint stays on
// loopback and accepts no wildcard of remote origins. rysh's own client dials
// without an Origin header, so it needs no allow-list entry at all.
func TestLaunchArgsAllowNoRemoteOrigins(t *testing.T) {
	for _, o := range []LaunchOptions{
		{UserDataDir: "/tmp/x", Headless: true},
		{UserDataDir: "/tmp/x"},
	} {
		for _, a := range launchArgs(o) {
			if strings.HasPrefix(a, "--remote-allow-origins") {
				t.Errorf("launch passes %q: DevTools must not accept remote origins (design 120 B-2)", a)
			}
			if strings.HasPrefix(a, "--remote-debugging-address") {
				t.Errorf("launch passes %q: DevTools must stay on the default loopback bind (design 120 B-2)", a)
			}
		}
	}
}

// The client must keep dialing WITHOUT an Origin header: with no
// --remote-allow-origins, Chromium refuses any upgrade that carries one.
func TestConnectSendsNoOrigin(t *testing.T) {
	origin := make(chan string, 1)
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, present := r.Header["Origin"]
		if present {
			origin <- r.Header.Get("Origin")
		} else {
			origin <- "<none>"
		}
		c, err := up.Upgrade(w, r, nil)
		if err == nil {
			_ = c.Close()
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := connect(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = b.conn.Close() }()
	if got := <-origin; got != "<none>" {
		t.Errorf("DevTools dial sent Origin %q; it must send none (design 120 B-2)", got)
	}
}
