// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// G14 done-means (founder-tools 11-14): the planner and judge seats call the
// provider directly, outside the pane's usage path, so their tokens must be
// reported by the provider itself. ClaudeAPI reads the response's usage, and
// WithUsage hands it to the caller, also through the SecretNAT wrapper.
func TestWithUsageReportsTheAPIsTokens(t *testing.T) {
	for _, n := range []string{"RYSH_DIR", "RYSH_API_KEY", "RYSH_API_URL", "RYSH_PROVIDER", "ANTHROPIC_API_KEY"} {
		t.Setenv(n, "")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"m1","type":"message","role":"assistant","model":"claude-opus-5-5",` +
			`"content":[{"type":"text","text":"YES"}],` +
			`"usage":{"input_tokens":11,"output_tokens":7,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}`))
	}))
	defer srv.Close()
	p := filepath.Join(t.TempDir(), "rysh.config.yaml")
	if err := os.WriteFile(p, []byte("provider:\n  api_url: "+srv.URL+"\n  api_key: fake-seat-usage-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.LoadFrom(p)
	cfg.SystemPrompt = ""

	var got []UsageReport
	seat := WithUsage(NewSanitized(NewClaudeAPI(cfg), func(s string) string { return s }), func(u UsageReport) { got = append(got, u) })
	out, err := seat.Complete(context.Background(), "is it done?")
	if err != nil || out != "YES" {
		t.Fatalf("%q %v", out, err)
	}
	if len(got) != 1 {
		t.Fatalf("reports %+v", got)
	}
	u := got[0]
	if u.Provider != "anthropic" || u.Model != "claude-opus-5-5" || u.InTokens != 11 || u.OutTokens != 7 || u.CacheRead != 3 || u.CacheWrite != 2 {
		t.Fatalf("report %+v", u)
	}
}

type noUsage struct{}

func (noUsage) Name() string                                     { return "plain" }
func (noUsage) Complete(context.Context, string) (string, error) { return "ok", nil }

// A provider that cannot tell its tokens still answers; nothing is reported
// (never a made-up zero).
func TestWithUsageWithoutUsageReportsNothing(t *testing.T) {
	n := 0
	out, err := WithUsage(noUsage{}, func(UsageReport) { n++ }).Complete(context.Background(), "x")
	if err != nil || out != "ok" || n != 0 {
		t.Fatalf("%q %v %d", out, err, n)
	}
	if HasUsage(WithUsage(noUsage{}, nil)) {
		t.Fatal("a provider without usage claims it has it")
	}
}
