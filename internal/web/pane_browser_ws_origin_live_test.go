// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/rysh-ai/rysh-cli-code/internal/cdp"
)

// wsProbePage opens a WebSocket to every target in window.__targets, each
// with the login token as the token subprotocol (the strongest page: one that
// somehow holds a valid login), and records how each attempt ended.
const wsProbePage = `<!doctype html><html><body><script>
window.__ws = {};
for (const t of window.__targets || []) {
  try {
    const ws = new WebSocket(t.url, t.protocols);
    ws.onopen = () => { window.__ws[t.url] = "open"; ws.close(); };
    ws.onerror = () => { if (!window.__ws[t.url]) window.__ws[t.url] = "error"; };
    ws.onclose = () => { if (!window.__ws[t.url]) window.__ws[t.url] = "closed"; };
  } catch (e) { window.__ws[t.url] = "throw"; }
}
</script></body></html>`

// TestPaneBrowserPageCannotUpgradeToEitherDoor is security-lead BW-1 (ledger
// 1042): WebSockets never pass through the B-4 Fetch intercept, so until
// design 119 R-3 builds, the doors' own /ws Origin check (wsOriginAllowed) is
// what stops a page in a pane browser from driving the session. A REAL Chrome
// page on another loopback port, holding a VALID login token, tries both
// doors by 127.0.0.1 and by localhost; every attempt must fail. A Go client
// with no Origin and the same token upgrades, so the refusal is the Origin
// check and not a bad token.
func TestPaneBrowserPageCannotUpgradeToEitherDoor(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	if cdp.FindChromium() == "" {
		t.Skip("no Chromium/Chrome found — set RYSH_CHROMIUM_PATH to run this proof")
	}
	s, private, shared, creds := startTwoDoorServerS(t)
	tok, err := deviceJWT(s, creds, time.Now(), AccessTokenTTL)
	if err != nil {
		t.Fatal(err)
	}
	protocols := []string{TokenSubprotocol, TokenSubprotocolPrefix + tok}

	// The token is good: a non-browser client (no Origin) upgrades on the
	// shared door with it.
	d := websocket.Dialer{Subprotocols: protocols, HandshakeTimeout: 5 * time.Second}
	conn, resp, err := d.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws?stream=0", shared), nil)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("control dial with the token and no Origin failed (%d): %v — the test would prove nothing", code, err)
	}
	conn.Close()

	var targets []map[string]any
	for _, port := range []int{private, shared} {
		for _, host := range []string{"127.0.0.1", "localhost"} {
			targets = append(targets, map[string]any{
				"url":       fmt.Sprintf("ws://%s:%d/ws?stream=0", host, port),
				"protocols": protocols,
			})
		}
	}
	tj, _ := json.Marshal(targets)
	page := strings.Replace(wsProbePage, "<script>", "<script>window.__targets = "+string(tj)+";", 1)
	pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	}))
	t.Cleanup(pageSrv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	b, err := cdp.Launch(ctx, cdp.LaunchOptions{
		UserDataDir: t.TempDir(),
		Headless:    true,
		URL:         pageSrv.URL + "/",
		WaitTimeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatalf("launch chrome: %v", err)
	}
	t.Cleanup(b.Close)

	got := map[string]string{}
	deadline := time.Now().Add(30 * time.Second)
	for len(got) < len(targets) {
		if time.Now().After(deadline) {
			t.Fatalf("not every WebSocket attempt finished: %v", got)
		}
		time.Sleep(200 * time.Millisecond)
		got = map[string]string{}
		evalJSON(t, b, `JSON.stringify(window.__ws || {})`, &got)
	}
	for url, how := range got {
		if how == "open" {
			t.Errorf("a pane browser page upgraded to %s with a foreign Origin", url)
		}
	}
	t.Logf("pane browser page WebSocket attempts: %v", got)
}
