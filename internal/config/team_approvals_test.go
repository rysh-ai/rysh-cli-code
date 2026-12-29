// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"testing"
)

// T1b opt-in: upstream.team_approvals sends approvals from panes that are not
// shared in control mode. It sits in the upstream block, so an untrusted
// workspace resets it with the rest of upstream (ledger 368).
func TestTeamApprovalsOptInLoadsAndUntrustedResetsIt(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rysh.config.yaml")
	if err := os.WriteFile(p, []byte("upstream:\n  team_approvals: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadFromFile(p, applyDefaults())
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Upstream.TeamApprovals {
		t.Fatal("upstream.team_approvals: true did not load")
	}
	applyUntrusted(&cfg, applyDefaults())
	if cfg.Upstream.TeamApprovals {
		t.Fatal("an untrusted workspace kept the team approvals opt-in")
	}
}

// SHARED-PANES TG-1: upstream.approvals_together loads, and an untrusted
// workspace resets it with the rest of upstream.
func TestApprovalsTogetherLoadsAndUntrustedResetsIt(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rysh.config.yaml")
	if err := os.WriteFile(p, []byte("upstream:\n  approvals_together: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadFromFile(p, applyDefaults())
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Upstream.ApprovalsTogether {
		t.Fatal("upstream.approvals_together: true did not load")
	}
	applyUntrusted(&cfg, applyDefaults())
	if cfg.Upstream.ApprovalsTogether {
		t.Fatal("an untrusted workspace kept approvals_together")
	}
}
