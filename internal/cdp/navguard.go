// SPDX-License-Identifier: Apache-2.0

package cdp

// Navigation guard (design 120 B-1, security-lead ledger 1033): a rysh browser
// opens http and https pages only, and never saves a download.
//
// Two layers, because neither alone covers every way a page gets opened:
//
//	tool layer  CheckNavigableURL refuses the URL before CDP sees it, for every
//	            URL rysh itself opens (navigate, new_tab, Launch's URL, the web
//	            pane). This is the only layer that sees data: and chrome: —
//	            Fetch never pauses those (measured on Chrome 2026-11-26).
//	intercept   a browser-wide Fetch.enable on every Document request fails
//	            any non-http(s) URL that reaches the network stack (file: does),
//	            whoever started it: a link, a script, a redirect, a new tab.
//
// Until the S3 egress proxy (design 120 B-4), the session's own listeners
// (internal/ownports: web UI doors, bus) are refused the same two ways, and
// the intercept pauses EVERY resource type on those ports, not just
// documents, so a page cannot fetch() the session's API either. WebSockets
// never pass through Fetch: the doors' own Origin check covers those (design
// 119 R-3).
//
// What a page does with its OWN content stays allowed: a blob: or data: frame
// it creates inherits its http(s) origin, and Chrome itself already refuses a
// web page's navigation to file: or chrome: (measured). A blocked load fails
// with BlockedByClient, so the page shows Chrome's error page — visible, never
// a silent no-op.

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
)

// CheckNavigableURL reports whether rysh may open raw in a browser: an
// absolute http or https URL with a host, or exactly about:blank.
func CheckNavigableURL(raw string) error {
	if raw == "about:blank" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || !allowedScheme(u.Scheme) {
		return fmt.Errorf("browser: only http and https pages may be opened (refused %q)", schemeOf(raw))
	}
	return nil
}

func allowedScheme(s string) bool {
	s = strings.ToLower(s)
	return s == "http" || s == "https"
}

// schemeOf names what was refused without echoing the whole URL into errors
// and logs (a URL's query can carry a token).
func schemeOf(raw string) string {
	if i := strings.Index(raw, ":"); i > 0 {
		return raw[:i+1]
	}
	return "no scheme"
}

// checkURL is the tool-layer check for a URL this browser is asked to open.
func (b *Browser) checkURL(raw string) error {
	if err := CheckNavigableURL(raw); err != nil {
		return err
	}
	if u, err := url.Parse(raw); err == nil && isOwnListener(u) {
		return fmt.Errorf("browser: this rysh session's own listeners cannot be opened in a browser (port %s)", u.Port())
	}
	return nil
}

// isOwnListener reports whether u points at one of the session's own
// listeners. An explicit port is matched on any host (the doors may also be
// bound on a LAN address); a default 80/443 port only on a loopback host, so
// an own listener on 443 does not refuse the whole web.
func isOwnListener(u *url.URL) bool {
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		return err == nil && ownports.Has(n)
	}
	port := 80
	if strings.EqualFold(u.Scheme, "https") {
		port = 443
	}
	if !ownports.Has(port) {
		return false
	}
	h := u.Hostname()
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// fetchPatterns is the intercept's pattern set: every document (scheme
// check) plus every request of any type to an own listener port.
func fetchPatterns(own []int) []map[string]any {
	pats := []map[string]any{{"urlPattern": "*", "resourceType": "Document"}}
	for _, p := range own {
		pats = append(pats, map[string]any{"urlPattern": fmt.Sprintf("*://*:%d/*", p)})
	}
	return pats
}

// guardNavigation installs the intercept and the download denial on the
// whole browser (sessionless calls, so every current and future tab is
// covered). Launch fails when it cannot: a browser without the guard is not
// started.
func (b *Browser) guardNavigation() error {
	b.mu.Lock()
	prev := b.onEvent
	b.onEvent = func(method, sessionID string, params json.RawMessage) {
		if method == "Fetch.requestPaused" {
			b.answerPaused(sessionID, params)
			return
		}
		if prev != nil {
			prev(method, sessionID, params)
		}
	}
	b.mu.Unlock()

	// Subscribe before reading the list, so a listener that starts in
	// between is not missed (a duplicate Fetch.enable is harmless).
	// The refresh runs off the registering goroutine (a web server's Start
	// must not wait on a browser), one at a time per browser, and always sends
	// the list as it is NOW, so the last refresh to run is never stale.
	unwatch := ownports.Subscribe(func([]int) {
		go func() {
			b.refreshMu.Lock()
			defer b.refreshMu.Unlock()
			_, _ = b.call("", "Fetch.enable", map[string]any{"patterns": fetchPatterns(ownports.Ports())})
		}()
	})
	b.mu.Lock()
	b.unwatchOwn = unwatch
	b.mu.Unlock()
	if _, err := b.call("", "Fetch.enable", map[string]any{"patterns": fetchPatterns(ownports.Ports())}); err != nil {
		return fmt.Errorf("browser: navigation guard: %w", err)
	}
	if _, err := b.call("", "Browser.setDownloadBehavior", map[string]any{"behavior": "deny"}); err != nil {
		return fmt.Errorf("browser: deny downloads: %w", err)
	}
	return nil
}

// answerPaused lets an http(s) load that is not an own listener continue and
// fails anything else. Every paused request must be answered, or the page hangs.
func (b *Browser) answerPaused(sessionID string, params json.RawMessage) {
	var e struct {
		RequestID string `json:"requestId"`
		Request   struct {
			URL string `json:"url"`
		} `json:"request"`
	}
	if json.Unmarshal(params, &e) != nil || e.RequestID == "" {
		return
	}
	u, err := url.Parse(e.Request.URL)
	if err == nil && allowedScheme(u.Scheme) && !isOwnListener(u) {
		_, _ = b.call(sessionID, "Fetch.continueRequest", map[string]any{"requestId": e.RequestID})
		return
	}
	_, _ = b.call(sessionID, "Fetch.failRequest", map[string]any{"requestId": e.RequestID, "errorReason": "BlockedByClient"})
}

// unguard stops following ownports changes (Close calls it).
func (b *Browser) unguard() {
	b.mu.Lock()
	un := b.unwatchOwn
	b.unwatchOwn = nil
	b.mu.Unlock()
	if un != nil {
		un()
	}
}
