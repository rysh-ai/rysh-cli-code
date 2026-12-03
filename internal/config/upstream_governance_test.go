// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"testing"
)

// GW-FWD (founder-tools 11-14): a top-level `upstream: governance: true` was
// silently dropped (only a workspace entry's upstream block set it).
func TestTopLevelUpstreamGovernance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rysh.config.yaml")
	body := "upstream:\n  enabled: true\n  url: https://server.example\n  workspace: ws-1\n  api_key: repo-file-key-for-tests\n  governance: true\n  governance_on_partition: strict\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadFromFile(path, applyDefaults())
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Upstream.Governance || cfg.Upstream.GovernanceOnPartition != "strict" {
		t.Fatalf("governance %v, on_partition %q", cfg.Upstream.Governance, cfg.Upstream.GovernanceOnPartition)
	}
	// GV-1 (security-lead ledger 390): governance sends only to a server the
	// user configured. An untrusted repo's file may not name the URL or key
	// (nor switch governance on): the whole upstream block falls back.
	def := applyDefaults()
	applyUntrusted(&cfg, def)
	if cfg.Upstream.Governance {
		t.Fatal("an untrusted workspace kept governance on")
	}
	if cfg.Upstream.URL != def.Upstream.URL || cfg.Upstream.APIKey != def.Upstream.APIKey || cfg.Upstream.Workspace != def.Upstream.Workspace {
		t.Fatalf("an untrusted workspace's file named the server: url %q workspace %q key set %v", cfg.Upstream.URL, cfg.Upstream.Workspace, cfg.Upstream.APIKey != "")
	}
}
