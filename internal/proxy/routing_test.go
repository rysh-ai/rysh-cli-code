// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

func haikuRule() config.ProxyRoutingRule {
	return config.ProxyRoutingRule{Name: "small", Dialect: "anthropic", From: []string{"claude-opus-*"},
		To: "claude-haiku-4-5", MaxOutputTokens: 1024, NoTools: true}
}

func okUpstream() (*recordingUpstream, *httptest.Server) {
	return newRecordingUpstream(func(w http.ResponseWriter, _ *http.Request, _ int) {
		_, _ = w.Write([]byte(`{"usage":{"input_tokens":3,"output_tokens":2}}`))
	})
}

func sendTo(s *Server, body string, hdr ...string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/anthropic/p1/v1/messages", strings.NewReader(body))
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	s.ServeHTTP(rec, req)
	return rec
}

func TestRoutingRuleRewritesSmallRequest(t *testing.T) {
	up, srv := okUpstream()
	defer srv.Close()
	s := New(nil, nil, nil, map[string]string{"anthropic": srv.URL}, false)
	if err := s.SetRoutingRules([]config.ProxyRoutingRule{haikuRule()}); err != nil {
		t.Fatalf("SetRoutingRules: %v", err)
	}

	small := `{"max_tokens":512, "model" : "claude-opus-4-8","messages":[{"role":"user","content":"say \"model\": hi"}]}`
	if rec := sendTo(s, small); rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	want := strings.Replace(small, `"claude-opus-4-8"`, `"claude-haiku-4-5"`, 1)
	if got := up.body(0); got != want {
		t.Fatalf("upstream body\n got %s\nwant %s (only the model may change)", got, want)
	}
	a := s.RecentAudits(1)
	if len(a) != 1 || a[0].RequestedModel != "claude-opus-4-8" || a[0].Route != "small" {
		t.Fatalf("audit = %+v, want requested claude-opus-4-8 via rule small", a)
	}
	if line := a[0].String(); !strings.Contains(line, "claude-opus-4-8") {
		t.Fatalf("audit line %q does not name the requested model", line)
	}

	// Not small, tools offered, another model, no max_tokens, a subscription
	// request, two model keys: each goes as sent.
	for name, body := range map[string]string{
		"large":      `{"model":"claude-opus-4-8","max_tokens":4096}`,
		"tools":      `{"model":"claude-opus-4-8","max_tokens":10,"tools":[{"name":"x"}]}`,
		"unmatched":  `{"model":"claude-sonnet-4-5","max_tokens":10}`,
		"no bound":   `{"model":"claude-opus-4-8"}`,
		"two models": `{"model":"claude-opus-4-8","max_tokens":10,"model":"claude-opus-4-8"}`,
	} {
		n := up.count()
		sendTo(s, body)
		if got := up.body(n); got != body {
			t.Errorf("%s: upstream got %s, want it unchanged", name, got)
		}
		if a := s.RecentAudits(1); len(a) == 1 && a[0].RequestedModel != "" {
			t.Errorf("%s: audit says routed from %q", name, a[0].RequestedModel)
		}
	}
	n := up.count()
	sendTo(s, small, "Authorization", "Bearer "+claudeOAuthPrefix+"-test-not-a-token")
	if got := up.body(n); got != small {
		t.Errorf("subscription request was routed: %s", got)
	}
}

func TestRoutingRefusesCrossDialect(t *testing.T) {
	bad := map[string]config.ProxyRoutingRule{
		"other provider": {Dialect: "anthropic", From: []string{"claude-*"}, To: "gpt-4o-mini", MaxOutputTokens: 10},
		"unknown model":  {Dialect: "openai", From: []string{"gpt-*"}, To: "my-local-thing", MaxOutputTokens: 10},
		"gemini":         {Dialect: "gemini", From: []string{"gemini-*"}, To: "gemini-2.0-flash", MaxOutputTokens: 10},
		"no size bound":  {Dialect: "anthropic", From: []string{"claude-*"}, To: "claude-haiku-4-5"},
		"no from":        {Dialect: "anthropic", To: "claude-haiku-4-5", MaxOutputTokens: 10},
		"no dialect":     {From: []string{"claude-*"}, To: "claude-haiku-4-5", MaxOutputTokens: 10},
	}
	for name, r := range bad {
		if _, err := newRoutingRules([]config.ProxyRoutingRule{haikuRule(), r}); err == nil {
			t.Errorf("%s: rule accepted", name)
		}
	}
	if rr, err := newRoutingRules([]config.ProxyRoutingRule{haikuRule(),
		{Dialect: "openai", From: []string{"gpt-4.1"}, To: "gpt-4.1-mini", MaxBodyBytes: 4000}}); err != nil || rr == nil {
		t.Fatalf("good rules refused: %v", err)
	}
	if rr, err := newRoutingRules(nil); err != nil || rr != nil {
		t.Fatalf("no rules = %v %v, want nil nil", rr, err)
	}

	// A refused list leaves routing off: the request goes as sent.
	up, srv := okUpstream()
	defer srv.Close()
	s := New(nil, nil, nil, map[string]string{"anthropic": srv.URL}, false)
	if err := s.SetRoutingRules([]config.ProxyRoutingRule{haikuRule(), bad["other provider"]}); err == nil {
		t.Fatal("SetRoutingRules accepted a cross-dialect rule")
	}
	body := `{"model":"claude-opus-4-8","max_tokens":10}`
	sendTo(s, body)
	if got := up.body(0); got != body {
		t.Fatalf("routing on after a refused list: %s", got)
	}
}

func TestRoutingFailoverStillWorks(t *testing.T) {
	primary, psrv := newRecordingUpstream(func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	defer psrv.Close()
	secondary, ssrv := okUpstream()
	defer ssrv.Close()
	s := New(nil, nil, nil, map[string]string{"anthropic": psrv.URL}, false)
	s.SetFailover(config.ProxyFailoverConfig{Enabled: true,
		Upstreams: map[string][]config.FailoverUpstream{"anthropic": {{URL: ssrv.URL}}}})
	if err := s.SetRoutingRules([]config.ProxyRoutingRule{haikuRule()}); err != nil {
		t.Fatal(err)
	}
	if rec := sendTo(s, `{"model":"claude-opus-4-8","max_tokens":10}`); rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 from the secondary", rec.Code)
	}
	want := `{"model":"claude-haiku-4-5","max_tokens":10}`
	if primary.body(0) != want || secondary.body(0) != want {
		t.Fatalf("attempt bodies %q / %q, want both routed", primary.body(0), secondary.body(0))
	}
}

// The allowlist still decides: a routed model it does not allow is not used.
func TestRoutingRoutedModelMustBeAllowed(t *testing.T) {
	up, srv := okUpstream()
	defer srv.Close()
	s := New(nil, nil, nil, map[string]string{"anthropic": srv.URL}, false)
	s.SetModelRules(config.ProxyModelRules{Allow: []string{"claude-opus-*"}})
	if err := s.SetRoutingRules([]config.ProxyRoutingRule{haikuRule()}); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"claude-opus-4-8","max_tokens":10}`
	if rec := sendTo(s, body); rec.Code != http.StatusOK {
		t.Fatalf("status %d, want the request served as asked", rec.Code)
	}
	if got := up.body(0); got != body {
		t.Fatalf("routed to a model the allowlist refuses: %s", got)
	}
}

func TestRoutedUsageRecordCarriesSaving(t *testing.T) {
	u := Usage{InTokens: 1000, OutTokens: 200}
	// claude-opus 15/75 per Mtok, claude-haiku 0.8/4: (15000+15000) - (800+800) micro-USD.
	if got := routedSaving("claude-opus-4-8", "claude-haiku-4-5", u); got != 28400 {
		t.Fatalf("saving = %d, want 28400", got)
	}
	if got := routedSaving("claude-haiku-4-5", "claude-opus-4-8", u); got != 0 {
		t.Fatalf("a dearer routed model saved %d, want 0", got)
	}
	if got := routedSaving("not-a-priced-model", "claude-haiku-4-5", u); got != 0 {
		t.Fatalf("unpriced asked model saved %d, want 0", got)
	}
	if got := routedSaving("", "claude-haiku-4-5", u); got != 0 {
		t.Fatalf("unrouted call saved %d, want 0", got)
	}
}
