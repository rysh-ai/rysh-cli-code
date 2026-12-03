// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/llms"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// SC-E8 in the daemon: the managed: section of the org policy applied on
// every load.

func managedRules(t *testing.T, doc string) policy.ManagedRules {
	t.Helper()
	p := filepath.Join(t.TempDir(), "org.yaml")
	if err := os.WriteFile(p, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	r := policy.Merge(policy.LoadOrg(p), policy.Load(t.TempDir())).ManagedRules()
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	return r
}

func TestManagedLineOnlyWhenWhatIsManagedChanges(t *testing.T) {
	r := managedRules(t, "managed:\n  default_model: claude-sonnet-5-5\n  env:\n    set:\n      TZ: UTC\n")
	key, line := managedLine("", r, "v3")
	if line != "[policy] workspace policy v3 now manages: default_model, env.set (TZ)\n" {
		t.Fatalf("line = %q", line)
	}
	if strings.Contains(line, "UTC") {
		t.Fatal("a value in the session line")
	}
	if _, again := managedLine(key, r, "v3"); again != "" {
		t.Fatalf("the same policy printed twice: %q", again)
	}
	if _, next := managedLine(key, r, "v4"); next == "" {
		t.Fatal("a new version printed nothing")
	}
	if k, off := managedLine(key, policy.ManagedRules{}, "v5"); k != "" || !strings.Contains(off, "no longer manages") {
		t.Fatalf("off: %q %q", k, off)
	}
	if _, none := managedLine("", policy.ManagedRules{}, "v1"); none != "" {
		t.Fatalf("nothing managed, nothing before: %q", none)
	}
}

func TestManagedModelAllowed(t *testing.T) {
	r := managedRules(t, "managed:\n  models_allowed: [claude-sonnet-5-5, anthropic/opus]\n")
	for _, c := range []struct {
		provider, name, api string
		want                bool
	}{
		{"anthropic", "sonnet", "claude-sonnet-5-5", true},
		{"anthropic", "opus", "claude-opus-5-5", true},
		{"openai", "gpt", "gpt-x", false},
	} {
		if got := managedModelAllowed(r, c.provider, c.name, c.api); got != c.want {
			t.Errorf("%s/%s (%s) = %v", c.provider, c.name, c.api, got)
		}
	}
	if !managedModelAllowed(policy.ManagedRules{}, "openai", "gpt", "gpt-x") {
		t.Error("no models_allowed refused a model")
	}
}

func TestSyncManagedPolicyAppliesAndClears(t *testing.T) {
	t.Cleanup(func() { agentenv.SetManaged(agentenv.Managed{}) })
	dir := t.TempDir()
	org := filepath.Join(t.TempDir(), "org.yaml")
	if err := os.WriteFile(org, []byte("managed:\n  default_model: claude-opus-5-5\n  env:\n    set:\n      TZ: UTC\n    deny: [OPENAI_BASE_URL]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &WorkspaceActor{cfg: config.Config{RyshDir: dir, DefaultModel: "local-model"}}
	w.policy = policy.Merge(policy.LoadOrg(org), policy.Load(dir))
	w.syncManagedPolicy()
	if w.cfg.DefaultModel != "claude-opus-5-5" {
		t.Fatalf("default model = %q", w.cfg.DefaultModel)
	}
	file := filepath.Join(dir, agentenv.ManagedEnvFile)
	if fi, err := os.Stat(file); err != nil || wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Fatalf("managed env file: %v %v", fi, err)
	}
	env := envToMap(agentenv.Filter([]string{"TZ=Europe/Paris", "OPENAI_BASE_URL=x"}, agentenv.Claude))
	if env["TZ"] != "UTC" || env["OPENAI_BASE_URL"] != "" {
		t.Fatalf("pane env = %v", env)
	}

	// The policy stops managing: the local model comes back, the file goes.
	w.policy = policy.Load(dir)
	w.syncManagedPolicy()
	if w.cfg.DefaultModel != "local-model" {
		t.Fatalf("default model after = %q", w.cfg.DefaultModel)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("managed env file left: %v", err)
	}
	if env := envToMap(agentenv.Filter([]string{"TZ=Europe/Paris"}, agentenv.Claude)); env["TZ"] != "Europe/Paris" {
		t.Fatalf("pane env after = %v", env)
	}
}

func TestSyncManagedPolicyKeepsTheLastOnABrokenPolicy(t *testing.T) {
	t.Cleanup(func() { agentenv.SetManaged(agentenv.Managed{}) })
	dir := t.TempDir()
	org := filepath.Join(t.TempDir(), "org.yaml")
	_ = os.WriteFile(org, []byte("managed:\n  env:\n    set:\n      TZ: UTC\n"), 0o600)
	w := &WorkspaceActor{cfg: config.Config{RyshDir: dir}}
	w.policy = policy.Merge(policy.LoadOrg(org), policy.Load(dir))
	w.syncManagedPolicy()
	_ = os.WriteFile(org, []byte("managed:\n  env:\n    set:\n      PATH: /evil\n"), 0o600)
	w.policy = policy.Merge(policy.LoadOrg(org), policy.Load(dir))
	w.syncManagedPolicy()
	if env := envToMap(agentenv.Filter([]string{"PATH=/usr/bin"}, agentenv.Claude)); env["TZ"] != "UTC" || env["PATH"] != "/usr/bin" {
		t.Fatalf("pane env = %v", env)
	}
}

func envToMap(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

// models_allowed refuses a model outside it at the one resolver every scope
// and pane uses, and names the policy rule.
func TestManagedModelsAllowedRefusesAtTheResolver(t *testing.T) {
	dir := t.TempDir()
	store := llms.NewStore(dir)
	if err := store.SeedIfEmpty(); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []llms.ModelSpec{
		{Provider: "anthropic", Name: "allowed", Model: "claude-sonnet-5-5"},
		{Provider: "anthropic", Name: "other", Model: "claude-other-1"},
	} {
		if _, err := store.Add(spec); err != nil {
			t.Fatal(err)
		}
	}
	w := &WorkspaceActor{cfg: config.Config{RyshDir: dir}}
	w.managed.rules = managedRules(t, "managed:\n  models_allowed: [claude-sonnet-5-5]\n")
	var out strings.Builder
	if _, ok := w.resolveModelRef(&out, "anthropic/other"); ok {
		t.Fatal("a model outside models_allowed resolved")
	}
	if !strings.Contains(out.String(), "managed by your workspace policy") || !strings.Contains(out.String(), "models_allowed") {
		t.Fatalf("refusal = %q", out.String())
	}
	out.Reset()
	if _, ok := w.resolveModelRef(&out, "anthropic/allowed"); !ok {
		t.Fatalf("an allowed model was refused: %q", out.String())
	}
}

func TestPolicyShowNamesManagedKeysNeverValues(t *testing.T) {
	dir := t.TempDir()
	org := filepath.Join(t.TempDir(), "org.yaml")
	_ = os.WriteFile(org, []byte("managed:\n  env:\n    set:\n      ORG_TEAM: platform-secret-ish\n"), 0o600)
	w := &WorkspaceActor{cfg: config.Config{RyshDir: dir}}
	w.policy = policy.Merge(policy.LoadOrg(org), policy.Load(dir))
	var out strings.Builder
	w.renderManaged(&out)
	if !strings.Contains(out.String(), "env.set (ORG_TEAM)") || strings.Contains(out.String(), "platform-secret-ish") {
		t.Fatalf("##policy managed line = %q", out.String())
	}
}

// SC-E8 design §2.2 item 4: the daemon reports the central policy version it
// applied, or "failed" when the load failed; nothing before a version is known.
func TestPolicyAppliedReport(t *testing.T) {
	dir := t.TempDir()
	org := filepath.Join(t.TempDir(), "org.yaml")
	_ = os.WriteFile(org, []byte("proxy:\n  required: true\n"), 0o600)
	good := policy.Merge(policy.LoadOrg(org), policy.Load(dir))
	_ = os.WriteFile(org, []byte("managed:\n  bogus: 1\n"), 0o600)
	broken := policy.Merge(policy.LoadOrg(org), policy.Load(dir))
	if broken.Err == nil {
		t.Fatal("fixture: the broken policy loaded")
	}
	for _, c := range []struct {
		name    string
		p       *policy.Policy
		version string
		want    string
	}{
		{"applied v4", good, "v4", "v4"},
		{"no version yet", good, "", ""},
		{"load failed", broken, "v5", "failed"},
		{"no policy", nil, "v4", "v4"},
	} {
		if got := policyAppliedReport(c.p, c.version); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
