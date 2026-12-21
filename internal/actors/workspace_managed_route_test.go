// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/proxy"
)

// ROUTE (security-lead-rysh-code row 16122): every policy load hands the
// proxy the managed models that routing must respect, and a policy that stops
// managing them clears them.
func TestSyncManagedPolicyPinsRouting(t *testing.T) {
	t.Cleanup(func() { agentenv.SetManaged(agentenv.Managed{}) })
	dir := t.TempDir()
	org := filepath.Join(t.TempDir(), "org.yaml")
	if err := os.WriteFile(org, []byte("managed:\n  default_model: claude-opus-5-5\n  models_allowed: [claude-opus-5-5, anthropic/claude-haiku-4-5]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := proxy.New(nil, nil, nil, nil, false)
	w := &WorkspaceActor{cfg: config.Config{RyshDir: dir}, proxyServer: srv}
	w.policy = policy.Merge(policy.LoadOrg(org), policy.Load(dir))
	w.syncManagedPolicy()
	if pinned, allowed := srv.RoutingPolicy(); pinned != "claude-opus-5-5" || len(allowed) != 2 {
		t.Fatalf("routing policy = %q %v, want the managed default model and models_allowed", pinned, allowed)
	}

	w.policy = policy.Load(dir)
	w.syncManagedPolicy()
	if pinned, allowed := srv.RoutingPolicy(); pinned != "" || allowed != nil {
		t.Fatalf("routing policy after = %q %v, want none", pinned, allowed)
	}
}
