// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// TestPolicyOrgFileFromConfig: `policy.org_file` maps into Config with "~"
// expansion and an absolute result, and stays empty when not configured (the
// no-org-policy path must be indistinguishable from before the feature).
func TestPolicyOrgFileFromConfig(t *testing.T) {
	writeConfig(t, "policy:\n  org_file: /etc/rysh/org-policy.yaml\n")
	cfg, err := loadFrom("", new(strings.Builder))
	if err != nil {
		t.Fatalf("loadFrom: %v", err)
	}
	// Made absolute: unchanged on unix, on the current drive on Windows
	// (C:\etc\rysh\..., G10).
	if want, _ := filepath.Abs("/etc/rysh/org-policy.yaml"); cfg.Policy.OrgFile != want {
		t.Errorf("Policy.OrgFile = %q, want %q", cfg.Policy.OrgFile, want)
	}

	// "~" expands to the (test-scoped) home directory.
	home := t.TempDir()
	wintest.SetHome(t, home)
	writeConfig(t, "policy:\n  org_file: ~/org-policy.yaml\n")
	cfg, err = loadFrom("", new(strings.Builder))
	if err != nil {
		t.Fatalf("loadFrom: %v", err)
	}
	if want := filepath.Join(home, "org-policy.yaml"); cfg.Policy.OrgFile != want {
		t.Errorf("Policy.OrgFile = %q, want %q", cfg.Policy.OrgFile, want)
	}

	// Not configured → empty (project policy only).
	writeConfig(t, "rysh:\n  session_name: no-org\n")
	cfg, err = loadFrom("", new(strings.Builder))
	if err != nil {
		t.Fatalf("loadFrom: %v", err)
	}
	if cfg.Policy.OrgFile != "" {
		t.Errorf("Policy.OrgFile = %q, want empty when unconfigured", cfg.Policy.OrgFile)
	}
}

// TestPolicyOrgFileEnvOverride: RYSH_ORG_POLICY wins over the config file.
func TestPolicyOrgFileEnvOverride(t *testing.T) {
	writeConfig(t, "policy:\n  org_file: /etc/rysh/org-policy.yaml\n")
	other := filepath.Join(t.TempDir(), "override.yaml")
	if err := os.WriteFile(other, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RYSH_ORG_POLICY", other)
	cfg, err := loadFrom("", new(strings.Builder))
	if err != nil {
		t.Fatalf("loadFrom: %v", err)
	}
	if cfg.Policy.OrgFile != other {
		t.Errorf("Policy.OrgFile = %q, want env override %q", cfg.Policy.OrgFile, other)
	}
}

// TestPolicyOrgRepoFromConfig (POLICY-CODE step 3): `policy.org_repo` with
// org_repo_sha (and optional org_repo_path) becomes the pinned org policy
// source; with org_file also set the source carries the conflict, so the
// org policy fails closed instead of picking one.
func TestPolicyOrgRepoFromConfig(t *testing.T) {
	repo := t.TempDir()
	sha := strings.Repeat("a", 40)
	writeConfig(t, "policy:\n  org_repo: "+repo+"\n  org_repo_sha: "+sha+"\n  org_repo_path: org/policy.yaml\n")
	cfg, err := loadFrom("", new(strings.Builder))
	if err != nil {
		t.Fatalf("loadFrom: %v", err)
	}
	abs, _ := filepath.Abs(repo)
	if want := policy.PinnedOrgSource(abs, sha, "org/policy.yaml", false); want == "" || cfg.Policy.OrgFile != want {
		t.Errorf("Policy.OrgFile = %q, want %q", cfg.Policy.OrgFile, want)
	}

	writeConfig(t, "policy:\n  org_file: /etc/rysh/org-policy.yaml\n  org_repo: "+repo+"\n  org_repo_sha: "+sha+"\n")
	cfg, err = loadFrom("", new(strings.Builder))
	if err != nil {
		t.Fatalf("loadFrom: %v", err)
	}
	if want := policy.PinnedOrgSource(abs, sha, "", true); want == "" || cfg.Policy.OrgFile != want {
		t.Errorf("both set: Policy.OrgFile = %q, want the conflict source %q", cfg.Policy.OrgFile, want)
	}
}
