// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

// ROUTE: the routing rules survive the YAML boundary; no rules means none.
func TestProxyRoutingKeysFromFile(t *testing.T) {
	writeConfig(t, `
proxy:
  enabled: true
  routing:
    - name: small-to-haiku
      dialect: Anthropic
      from: ["claude-opus-*", "claude-sonnet-*"]
      to: claude-haiku-4-5
      max_output_tokens: 1024
      max_body_bytes: 20000
      no_tools: true
`)
	cfg, err := loadFrom("", new(strings.Builder))
	if err != nil {
		t.Fatalf("loadFrom: %v", err)
	}
	if len(cfg.Proxy.Routing) != 1 {
		t.Fatalf("routing rules = %d, want 1", len(cfg.Proxy.Routing))
	}
	r := cfg.Proxy.Routing[0]
	if r.Name != "small-to-haiku" || r.Dialect != "anthropic" || r.To != "claude-haiku-4-5" ||
		len(r.From) != 2 || r.From[1] != "claude-sonnet-*" || r.MaxOutputTokens != 1024 || r.MaxBodyBytes != 20000 || !r.NoTools {
		t.Fatalf("rule = %+v (dialect lowercased?)", r)
	}
}

func TestProxyRoutingAbsentIsNone(t *testing.T) {
	writeConfig(t, "proxy:\n  enabled: true\n")
	cfg, err := loadFrom("", new(strings.Builder))
	if err != nil {
		t.Fatalf("loadFrom: %v", err)
	}
	if len(cfg.Proxy.Routing) != 0 {
		t.Fatalf("routing = %+v, want none", cfg.Proxy.Routing)
	}
}
