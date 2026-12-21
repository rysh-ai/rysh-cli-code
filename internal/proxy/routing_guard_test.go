// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// ROUTE checks asked by security-lead-rysh-code row 16122 (T2 at F0).

// Only the one top-level string "model" is ever rewritten: a nested model, a
// model that is not a string, a duplicate key (also spelled with an escape) or
// a body that is not one object goes as sent.
func TestRoutingRewritesOnlyTopLevelModel(t *testing.T) {
	up, srv := okUpstream()
	defer srv.Close()
	s := New(nil, nil, nil, map[string]string{"anthropic": srv.URL}, false)
	if err := s.SetRoutingRules([]config.ProxyRoutingRule{haikuRule()}); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"nested only":      `{"max_tokens":10,"metadata":{"model":"claude-opus-4-8"}}`,
		"number model":     `{"model":7,"max_tokens":10}`,
		"object model":     `{"model":{"name":"claude-opus-4-8"},"max_tokens":10}`,
		"null model":       `{"model":null,"max_tokens":10}`,
		"escaped dup key":  `{"model":"claude-opus-4-8","max_tokens":10,"mod\u0065l":"claude-opus-4-8"}`,
		"array body":       `[{"model":"claude-opus-4-8","max_tokens":10}]`,
		"trailing object":  `{"model":"claude-opus-4-8","max_tokens":10}{"x":1}`,
		"cut off":          `{"model":"claude-opus-4-8","max_tokens":10`,
		"string max token": `{"model":"claude-opus-4-8","max_tokens":"10"}`,
	} {
		n := up.count()
		sendTo(s, body)
		if got := up.body(n); got != body {
			t.Errorf("%s: upstream got %s, want it unchanged", name, got)
		}
	}
	// Routed: every byte but the model's string stays, nested models included.
	body := "{ \"messages\":[{\"role\":\"user\",\"content\":\"model: claude-opus-4-8 \\u00e9\"}],\n \"model\":\t\"claude-opus-4-8\" ,\"metadata\":{\"model\":\"claude-opus-4-8\"},\"max_tokens\":8}"
	n := up.count()
	sendTo(s, body)
	want := strings.Replace(body, "\"model\":\t\"claude-opus-4-8\"", "\"model\":\t\"claude-haiku-4-5\"", 1)
	if got := up.body(n); got != want {
		t.Fatalf("routed body\n got %s\nwant %s", got, want)
	}
}

// A body over every rule's size bound is never parsed; with no byte bound in
// a rule, nothing over routingParseLimit is parsed either.
func TestRoutingSizeBoundBeforeParse(t *testing.T) {
	rr, err := newRoutingRules([]config.ProxyRoutingRule{{Name: "b", Dialect: "anthropic", From: []string{"claude-opus-*"},
		To: "claude-haiku-4-5", MaxBodyBytes: 200}})
	if err != nil {
		t.Fatal(err)
	}
	big := `{"model":"claude-opus-4-8","max_tokens":10,"pad":"` + strings.Repeat("x", 300) + `"}`
	before := routingParses.Load()
	if _, _, _, _, ok := rr.apply("anthropic", []byte(big)); ok {
		t.Fatal("a body over the byte bound was routed")
	}
	if got := routingParses.Load() - before; got != 0 {
		t.Fatalf("a body over every byte bound was parsed %d time(s), want 0", got)
	}
	small := `{"model":"claude-opus-4-8","max_tokens":10}`
	if _, _, _, _, ok := rr.apply("anthropic", []byte(small)); !ok {
		t.Fatal("a body inside the byte bound was not routed")
	}

	out, err := newRoutingRules([]config.ProxyRoutingRule{haikuRule()}) // max_output_tokens only
	if err != nil {
		t.Fatal(err)
	}
	huge := `{"model":"claude-opus-4-8","max_tokens":10,"pad":"` + strings.Repeat("x", routingParseLimit) + `"}`
	before = routingParses.Load()
	if _, _, _, _, ok := out.apply("anthropic", []byte(huge)); ok {
		t.Fatal("a body over routingParseLimit was routed")
	}
	if got := routingParses.Load() - before; got != 0 {
		t.Fatalf("a body over routingParseLimit was parsed %d time(s), want 0", got)
	}
}

type seenRequest struct{ host, path, apiKey, auth string }

// Routing changes the model and nothing about where the request goes or how
// it is signed: same upstream host and path, same key header as an unrouted
// request.
func TestRoutingKeepsUpstreamAndKey(t *testing.T) {
	var mu sync.Mutex
	var seen []seenRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, seenRequest{r.Host, r.URL.Path, r.Header.Get("x-api-key"), r.Header.Get("Authorization")})
		mu.Unlock()
		_, _ = w.Write([]byte(`{"usage":{"input_tokens":3,"output_tokens":2}}`))
	}))
	defer srv.Close()
	const fakeKey = "route-test-key-not-real"
	s := New(nil, nil, map[string]string{"anthropic": fakeKey}, map[string]string{"anthropic": srv.URL}, false)
	if err := s.SetRoutingRules([]config.ProxyRoutingRule{haikuRule()}); err != nil {
		t.Fatal(err)
	}
	sendTo(s, `{"model":"claude-sonnet-4-5","max_tokens":10}`) // unmatched: not routed
	sendTo(s, `{"model":"claude-opus-4-8","max_tokens":10}`)   // routed
	if a := s.RecentAudits(1); len(a) != 1 || a[0].RequestedModel != "claude-opus-4-8" {
		t.Fatalf("second request not routed: %+v", a)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("upstream saw %d requests, want 2", len(seen))
	}
	if seen[0] != seen[1] {
		t.Fatalf("routed request went %+v, unrouted %+v: only the model may change", seen[1], seen[0])
	}
	if seen[1].apiKey != fakeKey {
		t.Fatal("routed request does not carry the configured key")
	}
}

// A model the org policy pins is never routed away from: the managed
// default_model is not routed, and with managed.models_allowed set the routed
// model must be listed there too.
func TestRoutingNeverOnPolicyPinnedModel(t *testing.T) {
	up, srv := okUpstream()
	defer srv.Close()
	s := New(nil, nil, nil, map[string]string{"anthropic": srv.URL}, false)
	if err := s.SetRoutingRules([]config.ProxyRoutingRule{haikuRule()}); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"claude-opus-4-8","max_tokens":10}`
	routed := `{"model":"claude-haiku-4-5","max_tokens":10}`
	for _, c := range []struct {
		name    string
		def     string
		allowed []string
		want    string
	}{
		{"default model pinned", "claude-opus-4-8", nil, body},
		{"default model pinned by provider name", "anthropic/claude-opus-4-8", nil, body},
		{"routed model not in models_allowed", "", []string{"claude-opus-4-8"}, body},
		{"routed model in models_allowed", "", []string{"claude-opus-4-8", "claude-haiku-4-5"}, routed},
		{"no managed models", "", nil, routed},
	} {
		s.SetRoutingPolicy(c.def, c.allowed)
		n := up.count()
		sendTo(s, body)
		if got := up.body(n); got != c.want {
			t.Errorf("%s: upstream got %s, want %s", c.name, got, c.want)
		}
	}
}

// The audit line names the asked model, the routed model and the rule, and
// never the key or the prompt.
func TestRoutingAuditNamesModelsNotKeyOrPrompt(t *testing.T) {
	_, srv := okUpstream()
	defer srv.Close()
	const fakeKey = "route-audit-key-not-real"
	s := New(nil, nil, map[string]string{"anthropic": fakeKey}, map[string]string{"anthropic": srv.URL}, false)
	if err := s.SetRoutingRules([]config.ProxyRoutingRule{haikuRule()}); err != nil {
		t.Fatal(err)
	}
	const prompt = "route-audit-prompt-marker"
	sendTo(s, `{"model":"claude-opus-4-8","max_tokens":10,"messages":[{"role":"user","content":"`+prompt+`"}]}`)
	a := s.RecentAudits(1)
	if len(a) != 1 {
		t.Fatal("no audit line")
	}
	line := a[0].String()
	for _, want := range []string{"model=claude-haiku-4-5", "asked claude-opus-4-8", `rule "small"`} {
		if !strings.Contains(line, want) {
			t.Errorf("audit line %q lacks %q", line, want)
		}
	}
	for _, never := range []string{fakeKey, prompt} {
		if strings.Contains(line, never) || strings.Contains(a[0].RequestedModel+a[0].Route, never) {
			t.Errorf("audit line carries %q", never)
		}
	}
}
