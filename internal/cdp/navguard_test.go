// SPDX-License-Identifier: Apache-2.0

package cdp

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
)

// Design 120 B-1 (security-lead ledger 1033): pages open over http and https
// only. The tool layer refuses every other scheme before CDP sees it; a
// browser-wide Fetch intercept refuses any other scheme that reaches the
// network stack (file: is one, measured on Chrome); downloads are denied.

func TestCheckNavigableURL(t *testing.T) {
	for _, ok := range []string{"https://example.com/", "http://127.0.0.1:8080/x?y=1", "about:blank", "HTTPS://Example.com"} {
		if err := CheckNavigableURL(ok); err != nil {
			t.Errorf("CheckNavigableURL(%q) = %v, want allowed", ok, err)
		}
	}
	for _, bad := range []string{
		"file:///etc/hosts", "FILE:///etc/hosts", "chrome://version", "devtools://devtools/x",
		"data:text/html,hi", "javascript:alert(1)", "view-source:https://example.com",
		"blob:https://example.com/x", "ftp://example.com/", "about:config", "example.com",
		"http:///nohost", " file:///etc/hosts", "",
	} {
		if err := CheckNavigableURL(bad); err == nil {
			t.Errorf("CheckNavigableURL(%q) = nil, want refused", bad)
		}
	}
}

// fakeDevTools answers every CDP command with an empty result, records the
// methods it got, and can push events to the client.
type fakeDevTools struct {
	mu      sync.Mutex
	methods []string
	params  map[string][]json.RawMessage
	// sessions records the sessionId each method was sent on; results, when
	// set, is the canned result for a method (default {}).
	sessions map[string][]string
	results  map[string]string
	conn     *websocket.Conn
	ready    chan struct{}
}

func newFakeDevTools(t *testing.T) (*fakeDevTools, string) {
	t.Helper()
	f := &fakeDevTools{params: map[string][]json.RawMessage{}, sessions: map[string][]string{}, ready: make(chan struct{})}
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conn = c
		f.mu.Unlock()
		close(f.ready)
		for {
			_, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			var fr cdpFrame
			_ = json.Unmarshal(data, &fr)
			f.mu.Lock()
			f.methods = append(f.methods, fr.Method)
			f.params[fr.Method] = append(f.params[fr.Method], fr.Params)
			f.sessions[fr.Method] = append(f.sessions[fr.Method], fr.SessionID)
			res := `{}`
			if r, ok := f.results[fr.Method]; ok {
				res = r
			}
			f.mu.Unlock()
			out, _ := json.Marshal(cdpFrame{ID: fr.ID, Result: json.RawMessage(res)})
			f.mu.Lock()
			_ = c.WriteMessage(websocket.TextMessage, out)
			f.mu.Unlock()
		}
	}))
	t.Cleanup(srv.Close)
	return f, "ws" + strings.TrimPrefix(srv.URL, "http")
}

func (f *fakeDevTools) event(t *testing.T, method string, params string) {
	t.Helper()
	<-f.ready
	out, _ := json.Marshal(cdpFrame{Method: method, Params: json.RawMessage(params)})
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.conn.WriteMessage(websocket.TextMessage, out); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeDevTools) waitFor(t *testing.T, method string, n int) []json.RawMessage {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		got := append([]json.RawMessage(nil), f.params[method]...)
		f.mu.Unlock()
		if len(got) >= n {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t.Fatalf("no %d× %s; methods seen: %v", n, method, f.methods)
	return nil
}

func TestGuardNavigationEnablesInterceptAndDeniesDownloads(t *testing.T) {
	f, url := newFakeDevTools(t)
	b, err := connect(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.conn.Close() }()
	if err := b.guardNavigation(); err != nil {
		t.Fatalf("guardNavigation: %v", err)
	}
	defer b.unguard()
	en := f.waitFor(t, "Fetch.enable", 1)[0]
	if !strings.Contains(string(en), `"resourceType":"Document"`) || !strings.Contains(string(en), `"urlPattern":"*"`) {
		t.Errorf("Fetch.enable must intercept every Document request, got %s", en)
	}
	dl := f.waitFor(t, "Browser.setDownloadBehavior", 1)[0]
	if !strings.Contains(string(dl), `"behavior":"deny"`) {
		t.Errorf("downloads must be denied, got %s", dl)
	}
}

func TestGuardNavigationFailsBlockedSchemesAndContinuesHTTP(t *testing.T) {
	f, url := newFakeDevTools(t)
	b, err := connect(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.conn.Close() }()
	if err := b.guardNavigation(); err != nil {
		t.Fatalf("guardNavigation: %v", err)
	}
	f.event(t, "Fetch.requestPaused", `{"requestId":"r-file","resourceType":"Document","request":{"url":"file:///etc/hosts"}}`)
	f.event(t, "Fetch.requestPaused", `{"requestId":"r-http","resourceType":"Document","request":{"url":"https://example.com/"}}`)

	failed := f.waitFor(t, "Fetch.failRequest", 1)
	cont := f.waitFor(t, "Fetch.continueRequest", 1)
	if len(failed) != 1 || !strings.Contains(string(failed[0]), `"requestId":"r-file"`) || !strings.Contains(string(failed[0]), `"errorReason":"BlockedByClient"`) {
		t.Errorf("file: request must be failed BlockedByClient, got %s", failed)
	}
	if len(cont) != 1 || !strings.Contains(string(cont[0]), `"requestId":"r-http"`) {
		t.Errorf("https request must continue, got %s", cont)
	}
}

func TestNavigateActionsRefuseBlockedSchemes(t *testing.T) {
	f, url := newFakeDevTools(t)
	b, err := connect(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.conn.Close() }()
	b.sessionID = "s1"
	for _, action := range []string{"navigate", "new_tab"} {
		_, _, err := b.Do(action, json.RawMessage(`{"url":"file:///etc/hosts"}`))
		if err == nil || !strings.Contains(err.Error(), "http and https") {
			t.Errorf("%s file: = %v, want a visible http/https refusal", action, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.methods {
		if m == "Page.navigate" || m == "Target.createTarget" {
			t.Errorf("a refused URL must never reach CDP, saw %s", m)
		}
	}
}

// The live proof: on a real Chrome, a file: load that bypasses the tool layer
// (Page.navigate sent straight to CDP) is failed by the intercept, and an
// http page still loads. Skipped without a browser binary.
func TestIntegration_NavigationGuard(t *testing.T) {
	if FindChromium() == "" {
		t.Skip("no Chromium/Chrome binary available")
	}
	if testing.Short() {
		t.Skip("short mode")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html><title>guard-ok</title>ok</html>"))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b, err := Launch(ctx, LaunchOptions{UserDataDir: t.TempDir(), Headless: true, URL: srv.URL + "/"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	defer b.Close()
	if _, err := b.Page("Page.navigate", map[string]any{"url": "file:///etc/hosts"}); err != nil {
		t.Logf("Page.navigate file: returned %v", err)
	}
	b.waitReady(10 * time.Second)
	loc, _ := b.evaluate(`location.href`)
	if strings.Contains(string(loc), "file:") {
		t.Fatalf("a file: page loaded past the intercept: %s", loc)
	}
	if _, _, err := b.Do("navigate", json.RawMessage(`{"url":"`+srv.URL+`/"}`)); err != nil {
		t.Fatalf("http navigate after a block: %v", err)
	}
	title, _ := b.evaluate(`document.title`)
	if !strings.Contains(string(title), "guard-ok") {
		t.Errorf("http page did not load after the block: title %s", title)
	}
}

// Design 120 B-4: until the S3 egress proxy, a rysh browser never opens the
// session's own listeners (web UI doors, bus): not by the tool layer, and not
// by any request a page makes (every resource type on those ports is paused).
func TestOwnListenerRefusedAtToolLayer(t *testing.T) {
	f, url := newFakeDevTools(t)
	b, err := connect(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.conn.Close() }()
	b.sessionID = "s1"
	un := ownports.Register(41077)
	_, _, err = b.Do("navigate", json.RawMessage(`{"url":"http://127.0.0.1:41077/"}`))
	un()
	if err == nil || !strings.Contains(err.Error(), "own") {
		t.Fatalf("navigate to an own listener = %v, want a visible refusal", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.methods {
		if m == "Page.navigate" {
			t.Fatal("a refused own-listener URL reached CDP")
		}
	}
}

func TestOwnListenerPatternsFollowRegistrations(t *testing.T) {
	f, url := newFakeDevTools(t)
	b, err := connect(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.conn.Close() }()
	un1 := ownports.Register(41078)
	defer un1()
	if err := b.guardNavigation(); err != nil {
		t.Fatal(err)
	}
	defer b.unguard()
	first := f.waitFor(t, "Fetch.enable", 1)[0]
	if !strings.Contains(string(first), `"urlPattern":"*://*:41078/*"`) {
		t.Fatalf("Fetch.enable lacks the own-listener pattern: %s", first)
	}
	un2 := ownports.Register(41079) // a listener that starts after the browser
	defer un2()
	again := f.waitFor(t, "Fetch.enable", 2)[1]
	if !strings.Contains(string(again), `"urlPattern":"*://*:41079/*"`) {
		t.Fatalf("a later listener was not added to the live browser: %s", again)
	}
}

func TestAnswerPausedFailsOwnListenerSubresource(t *testing.T) {
	f, url := newFakeDevTools(t)
	b, err := connect(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.conn.Close() }()
	un := ownports.Register(41080)
	defer un()
	if err := b.guardNavigation(); err != nil {
		t.Fatal(err)
	}
	defer b.unguard()
	f.event(t, "Fetch.requestPaused", `{"requestId":"r-own","resourceType":"XHR","request":{"url":"http://localhost:41080/api/env"}}`)
	failed := f.waitFor(t, "Fetch.failRequest", 1)
	if !strings.Contains(string(failed[0]), `"requestId":"r-own"`) {
		t.Fatalf("own-listener XHR not failed: %s", failed)
	}
}

// Live B-4 proof on a real Chrome: with an "own" listener registered, a page
// on another origin cannot fetch() it, and a navigation to it sent straight
// to CDP (bypassing the tool layer) does not load it.
func TestIntegration_OwnListenerGuard(t *testing.T) {
	if FindChromium() == "" {
		t.Skip("no Chromium/Chrome binary available")
	}
	if testing.Short() {
		t.Skip("short mode")
	}
	var hits int
	var hitsMu sync.Mutex
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsMu.Lock()
		hits++
		hitsMu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = w.Write([]byte("<title>own-door</title>secret"))
	}))
	defer own.Close()
	ownPort := own.Listener.Addr().(*net.TCPAddr).Port
	un := ownports.Register(ownPort)
	defer un()

	page := servePage(t, `<html><title>other</title><body><script>
window.result = "pending";
fetch("http://127.0.0.1:`+strconv.Itoa(ownPort)+`/api").then(r => r.text()).then(t => { window.result = "read:" + t }, e => { window.result = "blocked" });
</script></body></html>`)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b, err := Launch(ctx, LaunchOptions{UserDataDir: t.TempDir(), Headless: true, URL: page})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	defer b.Close()
	var res string
	for i := 0; i < 50; i++ {
		raw, _ := b.evaluate(`window.result`)
		res = string(raw)
		if !strings.Contains(res, "pending") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(res, "blocked") {
		t.Fatalf("page fetch of an own listener = %s, want blocked", res)
	}
	_, _ = b.Page("Page.navigate", map[string]any{"url": own.URL + "/"})
	b.waitReady(10 * time.Second)
	if title, _ := b.evaluate(`document.title`); strings.Contains(string(title), "own-door") {
		t.Fatalf("own listener page loaded past the intercept")
	}
	hitsMu.Lock()
	defer hitsMu.Unlock()
	if hits != 0 {
		t.Fatalf("own listener got %d requests from the browser, want 0", hits)
	}
}
