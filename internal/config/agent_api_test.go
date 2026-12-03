// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"testing"
)

// SC-C3 (security-lead ledger 439 C3-3): upstream.agent_api lets the hosted
// agent API reach this daemon: "read" or "steer", default off, and read never
// implies steer. Anything else is off. It sits in the upstream block, so an
// untrusted workspace resets it with the rest of upstream (ledger 368).
func TestAgentAPIOptInLoadsAndUntrustedResetsIt(t *testing.T) {
	for in, want := range map[string]string{"read": "read", "steer": "steer", "STEER": "steer", " read ": "read",
		"off": "", "true": "", "yes": "", "write": "", "": ""} {
		p := filepath.Join(t.TempDir(), "rysh.config.yaml")
		if err := os.WriteFile(p, []byte("upstream:\n  agent_api: \""+in+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadFromFile(p, applyDefaults())
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Upstream.AgentAPI != want {
			t.Errorf("agent_api %q loaded as %q, want %q", in, cfg.Upstream.AgentAPI, want)
		}
		applyUntrusted(&cfg, applyDefaults())
		if cfg.Upstream.AgentAPI != "" {
			t.Errorf("an untrusted workspace kept agent_api %q", in)
		}
	}
	if applyDefaults().Upstream.AgentAPI != "" {
		t.Fatal("agent_api is not off by default")
	}
}
