// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rysh-ai/rysh-cli-shared/knowledge"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

const fakeGatewayKey = "rfk_test_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"

// ROUTE-P2: the two live tools POST to the family gateway only, with the
// gateway key as a Bearer header, and pass the server's text or error back.
func TestLiveRouteToolsCallTheGateway(t *testing.T) {
	var hits atomic.Int32
	var gotPath, gotAuth, gotBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		b, _ := io.ReadAll(r.Body)
		gotPath.Store(r.URL.Path)
		gotAuth.Store(r.Header.Get("Authorization"))
		gotBody.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/line_stops"):
			_, _ = io.WriteString(w, `{"error":"line must be a line name"}`)
		case strings.Contains(string(b), "redirect"):
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case strings.Contains(string(b), "boom"):
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "upstream says "+fakeGatewayKey)
		default:
			_, _ = io.WriteString(w, `{"text":"Live stops near King's Cross, London"}`)
		}
	}))
	defer srv.Close()

	ts := NewLiveRouteTools(srv.URL+"/api/family/llm", fakeGatewayKey)
	if len(ts) != 2 || ts[0].Spec().Name != knowledge.ToolNearbyStops || ts[1].Spec().Name != knowledge.ToolLineStops {
		t.Fatalf("tools = %v", ts)
	}
	if string(ts[0].Spec().Parameters) != string(knowledge.LiveRouteToolSpecs()[0].Parameters) || ts[0].RequiresApproval(nil) {
		t.Error("nearby_stops spec is not the shared one, or asks approval")
	}
	out, err := ts[0].Execute(context.Background(), json.RawMessage(`{"city":"London","near":"King's Cross"}`))
	if err != nil || out.Error != "" || out.Content != "Live stops near King's Cross, London" {
		t.Fatalf("nearby_stops: %+v %v", out, err)
	}
	if gotPath.Load() != "/api/family/llm/v1/tools/nearby_stops" || gotAuth.Load() != "Bearer "+fakeGatewayKey ||
		gotBody.Load() != `{"city":"London","near":"King's Cross"}` {
		t.Errorf("request: %v %v %v", gotPath.Load(), gotAuth.Load() == "Bearer "+fakeGatewayKey, gotBody.Load())
	}
	out, _ = ts[1].Execute(context.Background(), json.RawMessage(`{"city":"London","line":"x"}`))
	if out.Error != "line must be a line name" || out.ErrorKind != ErrKindValidation {
		t.Errorf("line_stops error: %+v", out)
	}
	for _, p := range []string{`{"near":"redirect"}`, `{"near":"boom"}`} {
		out, _ = ts[0].Execute(context.Background(), json.RawMessage(p))
		if out.Error == "" || strings.Contains(out.Error, fakeGatewayKey) || strings.Contains(out.Error, "upstream") {
			t.Errorf("%s: %+v, want the fixed not-answering error", p, out)
		}
	}
	if gotPath.Load() == "/elsewhere" {
		t.Error("a redirect was followed with the key")
	}
	// Bound to a family gateway only: never another URL, never without a key.
	for _, u := range []string{"", "https://api.anthropic.com", "https://example.com/api/family/llm/x", "http://example.com/api/family/llm", "ftp://x/api/family/llm"} {
		if NewLiveRouteTools(u, fakeGatewayKey) != nil {
			t.Errorf("%q: tools built for a non-gateway URL", u)
		}
	}
	if NewLiveRouteTools(srv.URL+"/api/family/llm", "") != nil {
		t.Error("tools built without a key")
	}
	for _, u := range []string{"https://heymates.example/api/family/llm", "https://heymates.example/api/mates/llm/"} {
		if len(NewLiveRouteTools(u, fakeGatewayKey)) != 2 {
			t.Errorf("%q: no tools for a gateway URL", u)
		}
	}
}

// security-lead 15426 LOW-1: a gateway URL with user info, a query or a
// fragment is refused, and a reply over 256 KiB gives the fixed error.
func TestLiveRouteToolsRefuseOddURLsAndBigReplies(t *testing.T) {
	for _, u := range []string{
		"https://user:pw@heymates.example/api/family/llm",
		"https://user@heymates.example/api/family/llm",
		"https://heymates.example/api/family/llm?x=1",
		"https://heymates.example/api/family/llm#frag",
	} {
		if NewLiveRouteTools(u, fakeGatewayKey) != nil {
			t.Errorf("%q: tools built", u)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"`+strings.Repeat("x", liveRouteMaxBody)+`"}`)
	}))
	defer srv.Close()
	ts := NewLiveRouteTools(srv.URL+"/api/family/llm", fakeGatewayKey)
	if len(ts) != 2 {
		t.Fatalf("tools = %v", ts)
	}
	out, err := ts[0].Execute(context.Background(), json.RawMessage(`{"city":"London","near":"Bank"}`))
	if err != nil || out.Error != errLiveRouteDown || out.Content != "" {
		t.Errorf("a reply over 256 KiB: content %d bytes, error %q, %v", len(out.Content), out.Error, err)
	}
}

// SC-E9 (CLI batch 5b TestOutboundInventory): the live route tools talk to the
// rysh server's family gateway, so in local-only mode they send nothing and
// the call ends in a refusal.
func TestLiveRouteToolsSendNothingInLocalOnlyMode(t *testing.T) {
	t.Setenv(localonly.EnvVar, "1")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"text":"Live stops near King's Cross, London"}`)
	}))
	defer srv.Close()
	ts := NewLiveRouteTools(srv.URL+"/api/family/llm", fakeGatewayKey)
	if len(ts) != 2 {
		t.Fatalf("tools = %v", ts)
	}
	for _, tool := range ts {
		out, err := tool.Execute(context.Background(), json.RawMessage(`{"city":"London","near":"King's Cross","line":"Victoria"}`))
		if err != nil || out.Error == "" || out.Content != "" {
			t.Errorf("%s in local-only mode = %+v %v, want a refusal", tool.Spec().Name, out, err)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("local-only mode: %d calls reached the family gateway, want 0", n)
	}
}

// The gateway key never goes through an environment proxy (5b62aedb row 16110
// F0 check, as memory.go 15521 MED-1): the client's transport has Proxy nil.
func TestLiveRouteClientHasNoProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	ts := NewLiveRouteTools("https://rysh.ai/api/family/llm", fakeGatewayKey)
	if len(ts) != 2 {
		t.Fatalf("tools = %v", ts)
	}
	for _, tool := range ts {
		lt, ok := tool.(*liveRouteTool)
		if !ok {
			t.Fatalf("%s is %T", tool.Spec().Name, tool)
		}
		tr, ok := lt.client.Transport.(*http.Transport)
		if !ok || tr == nil || tr.Proxy != nil {
			t.Errorf("%s transport %T (proxy set: %v), want an *http.Transport with Proxy nil", tool.Spec().Name, lt.client.Transport, ok && tr != nil && tr.Proxy != nil)
		}
	}
}
