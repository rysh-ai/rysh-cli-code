// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Fake tokens: only the sk-ant-oat / sk-ant-api prefixes matter.
const (
	fakeOAuthPane = "sk-ant-oat01-FAKE-PANE-STARTED-WITH"
	fakeOAuthA    = "sk-ant-oat01-FAKE-ACCOUNT-A"
	fakeOAuthB    = "sk-ant-oat01-FAKE-ACCOUNT-B"
	fakeAPIKey    = "sk-ant-api03-FAKE-PANE-KEY"
)

// switchableAccount is an active-account source the test flips mid-run, the
// way `##claude account use` rewrites the token file.
type switchableAccount struct{ token string }

func (a *switchableAccount) source() (string, bool) { return a.token, a.token != "" }

func sendAnthropic(t *testing.T, s *Server, set func(*http.Request)) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/anthropic/pane-1/v1/messages",
		strings.NewReader(`{"model":"claude-opus-5-5","messages":[]}`))
	set(req)
	s.ServeHTTP(httptest.NewRecorder(), req)
}

func bearer(tok string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) }
}

// TestClaudeAccount_SwitchWithoutRestart is the feature: a claude keeps sending
// the token it started with, and the proxy re-signs each request with whatever
// account is active NOW — so a switch lands on the very next request.
func TestClaudeAccount_SwitchWithoutRestart(t *testing.T) {
	var got capturedReq
	up := newFakeProvider(t, &got)
	defer up.Close()
	s := New(nil, nil, nil, map[string]string{"anthropic": up.URL}, false)
	acct := &switchableAccount{token: fakeOAuthA}
	s.SetClaudeAccountSource(acct.source)

	sendAnthropic(t, s, bearer(fakeOAuthPane))
	if got.authorization != "Bearer "+fakeOAuthA {
		t.Fatalf("request 1 upstream bearer = %q, want account A", got.authorization)
	}

	acct.token = fakeOAuthB // ##claude account use b
	sendAnthropic(t, s, bearer(fakeOAuthPane))
	if got.authorization != "Bearer "+fakeOAuthB {
		t.Fatalf("after the switch the upstream bearer = %q, want account B", got.authorization)
	}
	if got.hits != 2 {
		t.Fatalf("hits = %d, want 2", got.hits)
	}
}

// TestClaudeAccount_PassThroughCases: everything that is not "an OAuth claude
// while an OAuth account is active" leaves the caller's credential alone.
func TestClaudeAccount_PassThroughCases(t *testing.T) {
	cases := []struct {
		name     string
		active   string
		set      func(*http.Request)
		wantAuth string
		wantKey  string
	}{
		{"no active account", "", bearer(fakeOAuthPane), "Bearer " + fakeOAuthPane, ""},
		{"api-key caller", fakeOAuthA, func(r *http.Request) { r.Header.Set("x-api-key", fakeAPIKey) }, "", fakeAPIKey},
		{"non-oauth bearer", fakeOAuthA, bearer("BEARER_SNAT_000001"), "Bearer BEARER_SNAT_000001", ""},
		{"active token not oauth", fakeAPIKey, bearer(fakeOAuthPane), "Bearer " + fakeOAuthPane, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got capturedReq
			up := newFakeProvider(t, &got)
			defer up.Close()
			s := New(nil, nil, nil, map[string]string{"anthropic": up.URL}, false)
			acct := &switchableAccount{token: c.active}
			s.SetClaudeAccountSource(acct.source)
			sendAnthropic(t, s, c.set)
			if got.authorization != c.wantAuth || got.xAPIKey != c.wantKey {
				t.Fatalf("upstream Authorization=%q x-api-key=%q, want %q / %q",
					got.authorization, got.xAPIKey, c.wantAuth, c.wantKey)
			}
		})
	}
}

// TestClaudeAccount_ConfiguredKeyWins: a proxy-side anthropic API key is the
// operator's explicit choice and stays authoritative.
func TestClaudeAccount_ConfiguredKeyWins(t *testing.T) {
	var got capturedReq
	up := newFakeProvider(t, &got)
	defer up.Close()
	s := New(nil, nil, map[string]string{"anthropic": "sk-ant-real"},
		map[string]string{"anthropic": up.URL}, false)
	acct := &switchableAccount{token: fakeOAuthA}
	s.SetClaudeAccountSource(acct.source)
	sendAnthropic(t, s, bearer(fakeOAuthPane))
	if got.xAPIKey != "sk-ant-real" || got.authorization != "" {
		t.Fatalf("upstream x-api-key=%q Authorization=%q, want the configured key only",
			got.xAPIKey, got.authorization)
	}
}

// TestClaudeAccount_OtherDialectsUntouched: an openai bearer that happens to
// look like a claude token is not anthropic traffic and is never re-signed.
func TestClaudeAccount_OtherDialectsUntouched(t *testing.T) {
	var got capturedReq
	up := newFakeProvider(t, &got)
	defer up.Close()
	s := New(nil, nil, nil, map[string]string{"openai": up.URL}, false)
	acct := &switchableAccount{token: fakeOAuthA}
	s.SetClaudeAccountSource(acct.source)
	req := httptest.NewRequest(http.MethodPost, "/openai/pane-1/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o"}`))
	req.Header.Set("Authorization", "Bearer "+fakeOAuthPane)
	s.ServeHTTP(httptest.NewRecorder(), req)
	if got.authorization != "Bearer "+fakeOAuthPane {
		t.Fatalf("openai upstream bearer = %q, want the caller's own", got.authorization)
	}
}
