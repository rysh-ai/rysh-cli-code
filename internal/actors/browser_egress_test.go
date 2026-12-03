// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane"
	"github.com/rysh-ai/rysh-cli-code/internal/browserpane/egress"
	"github.com/rysh-ai/rysh-cli-code/internal/paneports"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// Design 120 S3b: the pane browser's egress rules.

func egressTestDir(t *testing.T, policyYAML string) string {
	t.Helper()
	dir := t.TempDir()
	if policyYAML != "" {
		if err := os.WriteFile(filepath.Join(dir, policy.FileName), []byte(policyYAML), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, sandbox.FileName), []byte("profiles:\n  offline:\n    network: off\n  online:\n    network: on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func egressRulesFor(t *testing.T, dir, pane string, meta map[string]string, known bool, scan func(map[string]int) ([]paneports.Listener, error)) egress.Rules {
	t.Helper()
	src := browserEgressFor(dir, "", nil, nil, browserpane.New(),
		func(id string) (map[string]string, int, bool) {
			if id != pane || !known {
				return nil, 0, false
			}
			return meta, 4242, true
		}, scan)
	cfg, err := src(pane)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rules == nil || cfg.Pane != pane || cfg.Controller == nil || cfg.Controller() != "agent" {
		t.Fatalf("config for %s: rules %v pane %q", pane, cfg.Rules != nil, cfg.Pane)
	}
	return cfg.Rules()
}

func TestBrowserEgressFollowsThePolicyOnDisk(t *testing.T) {
	dir := egressTestDir(t, "browser:\n  egress: allowlist\n  allow: [docs.example.com]\n")
	src := browserEgressFor(dir, "", nil, nil, browserpane.New(),
		func(string) (map[string]string, int, bool) { return nil, 0, true }, nil)
	cfg, err := src("p1")
	if err != nil {
		t.Fatal(err)
	}
	if r := cfg.Rules(); r.Mode != egress.Allowlist || !slices.Equal(r.Allow, []string{"docs.example.com"}) {
		t.Fatalf("rules = %+v, want the allowlist from policy.yaml", r)
	}
	// Re-read at each connection: a change on disk applies without a relaunch.
	if err := os.WriteFile(filepath.Join(dir, policy.FileName), []byte("browser:\n  egress: off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := cfg.Rules(); r.Mode != egress.Off {
		t.Errorf("after policy.yaml says off, mode = %q", r.Mode)
	}
	// A broken file is egress off.
	if err := os.WriteFile(filepath.Join(dir, policy.FileName), []byte("browser: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := cfg.Rules(); r.Mode != egress.Off {
		t.Errorf("broken policy.yaml: mode = %q, want off", r.Mode)
	}
}

func TestBrowserEgressNetworkOffSandboxIsOff(t *testing.T) {
	dir := egressTestDir(t, "")
	for name, tc := range map[string]struct {
		meta  map[string]string
		known bool
		want  egress.Mode
	}{
		"no sandbox":           {nil, true, egress.Open},
		"sandbox with network": {map[string]string{metaAgentSandbox: "online"}, true, egress.Open},
		"sandbox network off":  {map[string]string{metaAgentSandbox: "offline"}, true, egress.Off},
		"profile not found":    {map[string]string{metaAgentSandbox: "nosuch"}, true, egress.Off},
		"pane unknown":         {nil, false, egress.Off},
	} {
		if got := egressRulesFor(t, dir, "p1", tc.meta, tc.known, nil).Mode; got != tc.want {
			t.Errorf("%s: mode %q, want %q", name, got, tc.want)
		}
	}
}

// Loopback: only ports the pane's own processes listen on.
func TestBrowserEgressLoopbackOnlyThePanesPorts(t *testing.T) {
	dir := egressTestDir(t, "")
	var roots map[string]int
	scan := func(r map[string]int) ([]paneports.Listener, error) {
		roots = r
		return []paneports.Listener{{Port: 5173, Pane: "p1"}, {Port: 8080, Pane: "p2"}}, nil
	}
	r := egressRulesFor(t, dir, "p1", nil, true, scan)
	if r.LoopbackPorts == nil {
		t.Fatal("no loopback port source")
	}
	if got := r.LoopbackPorts(); !slices.Equal(got, []int{5173}) {
		t.Errorf("loopback ports = %v, want only p1's 5173", got)
	}
	if roots["p1"] != 4242 || len(roots) != 1 {
		t.Errorf("scanned roots %v, want only p1's shell", roots)
	}
}

// openEgressForTest gives this test's pane browsers open egress, with
// loopback to the given ports only (the test's own pages).
func openEgressForTest(t *testing.T, loopbackPorts ...int) {
	t.Helper()
	browserpane.SetEgressSource(func(string) (egress.Config, error) {
		return egress.Config{Rules: func() egress.Rules {
			return egress.Rules{Mode: egress.Open, LoopbackPorts: func() []int { return loopbackPorts }}
		}}, nil
	})
	t.Cleanup(func() { browserpane.SetEgressSource(nil) })
}
