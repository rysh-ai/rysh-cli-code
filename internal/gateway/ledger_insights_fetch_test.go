// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// TEAM-INSIGHTS manager page: the daemon reads the upstream insights with its
// own key and hands back the status and JSON body unchanged. No redirect is
// followed, no proxy from the environment is used, and only an https upstream
// (or a loopback one) is called.

func insightsClient(t *testing.T, mods ...func(*config.UpstreamConfig)) (*LedgerClient, *[]*http.Request, *func(*http.Request) *http.Response) {
	t.Helper()
	c := newClient(t, newUpstreamStub(0), "d-1", mods...)
	var got []*http.Request
	answer := func(*http.Request) *http.Response { return jsonResponse(http.StatusOK, []byte(`{"weeks":[]}`), nil) }
	c.insightsDo = func(req *http.Request) (*http.Response, error) {
		got = append(got, req)
		return answer(req), nil
	}
	return c, &got, &answer
}

func TestFetchInsightsPassesStatusAndBodyWithTheKey(t *testing.T) {
	c, got, answer := insightsClient(t)
	status, body, err := c.FetchInsights(context.Background(), 4)
	if err != nil || status != http.StatusOK || string(body) != `{"weeks":[]}` {
		t.Fatalf("200: %d %s %v", status, body, err)
	}
	if len(*got) != 1 {
		t.Fatalf("calls = %d, want 1", len(*got))
	}
	req := (*got)[0]
	if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != "server.example" ||
		req.URL.Path != "/api/workspaces/ws-1/insights" || req.URL.RawQuery != "weeks=4" {
		t.Fatalf("request = %s %s", req.Method, req.URL)
	}
	// Presence only: the key's value is never read back in a test.
	if req.Header.Get("X-API-Key") == "" || req.Header.Get("Authorization") == "" {
		t.Fatal("the upstream call carried no key")
	}
	*answer = func(*http.Request) *http.Response {
		return jsonResponse(http.StatusForbidden, []byte(`{"error":"admin only"}`), nil)
	}
	status, body, err = c.FetchInsights(context.Background(), 2)
	if err != nil || status != http.StatusForbidden || string(body) != `{"error":"admin only"}` {
		t.Fatalf("403 not passed through: %d %s %v", status, body, err)
	}
}

func TestFetchInsightsWithoutUpstreamCallsNothing(t *testing.T) {
	for name, mod := range map[string]func(*config.UpstreamConfig){
		"governance off": func(u *config.UpstreamConfig) { u.Governance = false },
		"no workspace":   func(u *config.UpstreamConfig) { u.Workspace = "" },
	} {
		c, got, _ := insightsClient(t, mod)
		if _, _, err := c.FetchInsights(context.Background(), 2); !errors.Is(err, ErrNoUpstream) || len(*got) != 0 {
			t.Errorf("%s: err %v, calls %d; want ErrNoUpstream and no call", name, err, len(*got))
		}
	}
	var nilClient *LedgerClient
	if _, _, err := nilClient.FetchInsights(context.Background(), 2); !errors.Is(err, ErrNoUpstream) {
		t.Errorf("nil client: %v, want ErrNoUpstream", err)
	}
}

func TestFetchInsightsRefusesBadInputsAndAnswers(t *testing.T) {
	for _, weeks := range []int{0, 13, -1} {
		c, got, _ := insightsClient(t)
		if _, _, err := c.FetchInsights(context.Background(), weeks); err == nil || len(*got) != 0 {
			t.Errorf("weeks %d: err %v, calls %d; want an error and no call", weeks, err, len(*got))
		}
	}
	c, got, _ := insightsClient(t, func(u *config.UpstreamConfig) { u.URL = "http://server.example" })
	if _, _, err := c.FetchInsights(context.Background(), 2); err == nil || errors.Is(err, ErrNoUpstream) || len(*got) != 0 {
		t.Errorf("plain http upstream: err %v, calls %d; want an error and no call", err, len(*got))
	}

	c, _, answer := insightsClient(t)
	*answer = func(*http.Request) *http.Response {
		h := http.Header{}
		h.Set("Location", "https://elsewhere.example/x")
		return jsonResponse(http.StatusFound, nil, h)
	}
	if _, _, err := c.FetchInsights(context.Background(), 2); err == nil || errors.Is(err, ErrNoUpstream) {
		t.Errorf("redirect: %v, want an error", err)
	}
	*answer = func(*http.Request) *http.Response {
		return jsonResponse(http.StatusBadGateway, []byte("<html>bad gateway</html>"), nil)
	}
	status, body, err := c.FetchInsights(context.Background(), 2)
	if err != nil || status != http.StatusBadGateway || !strings.HasPrefix(string(body), `{"error":`) {
		t.Errorf("non-JSON body: %d %s %v; want the status with a JSON error body", status, body, err)
	}
	*answer = func(*http.Request) *http.Response {
		return jsonResponse(http.StatusOK, []byte(`"`+strings.Repeat("a", insightsMaxBody)+`"`), nil)
	}
	if _, _, err := c.FetchInsights(context.Background(), 2); err == nil {
		t.Error("a body over the limit was passed on")
	}
}

func TestInsightsClientFollowsNoRedirectAndUsesNoProxy(t *testing.T) {
	cl := insightsHTTPClient()
	// The read carries the daemon key, so it is the key client (LEDGER-KEY-CLIENT):
	// keyTransport over a base with no proxy from the environment.
	tr, ok := cl.Transport.(*keyTransport)
	if !ok || tr.base == nil || tr.base.Proxy != nil {
		t.Fatal("the insights client must be the key client: keyTransport, no proxy from the environment")
	}
	reached := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer target.Close()
	from := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer from.Close()
	resp, err := cl.Get(from.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || reached {
		t.Fatalf("status %d, redirect target reached %v; want 302 and not reached", resp.StatusCode, reached)
	}
}
