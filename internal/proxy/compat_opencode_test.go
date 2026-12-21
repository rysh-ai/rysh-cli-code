// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// OPENCODE-ADAPTER: OpenCode goes from watched to governed, like codex and
// grok, through its own config home. Sources (anomalyco/opencode at
// fcafe023c487, read 2026-12-07): OPENCODE_CONFIG_DIR replaces the global
// config directory (packages/util/src/global.ts, packages/cli/src/index.ts);
// OPENCODE_CONFIG_CONTENT loads above every project file
// (packages/core/src/config.ts: above = [content, managed]); policies from the
// global file outrank a project's (opencode.ai/docs/policies, "A repository
// cannot re-enable a provider you deny globally"); clients find the shared
// service under XDG_STATE_HOME (packages/cli/src/services/service-config.ts);
// the Anthropic package's default base URL is https://api.anthropic.com/v1,
// with /messages added (packages/ai/src/protocols/anthropic-messages.ts).

type openCodeConfig struct {
	Providers map[string]struct {
		Settings struct {
			BaseURL string `json:"baseURL"`
		} `json:"settings"`
	} `json:"providers"`
	Policies []struct {
		Action, Resource, Effect string
	} `json:"policies"`
}

func TestOpenCodeProfileIsGovernedByAdapter(t *testing.T) {
	o, ok := ProfileFor("opencode")
	if !ok || o.Dialect != "anthropic" || o.EnvIsEnough || !o.Governable() || o.adaptEnv == nil {
		t.Fatalf("opencode profile = %+v (ok %v, adapter %v)", o, ok, o.adaptEnv != nil)
	}
	if !strings.Contains(o.Note, "adapter") {
		t.Errorf("note does not name the adapter: %q", o.Note)
	}
	if o.AdapterLogin(t.TempDir()) != "" {
		t.Error("opencode keeps no login in its adapter home, yet one is reported")
	}
}

func TestOpenCodeAdapterPinsAnthropicAtTheProxy(t *testing.T) {
	o, _ := ProfileFor("opencode")
	dir := filepath.Join(t.TempDir(), "opencode")
	base := "http://127.0.0.1:9/anthropic/pane-1"
	env, err := o.AdaptSpawn(base, dir)
	if err != nil {
		t.Fatal(err)
	}
	cfgDir, stateDir := filepath.Join(dir, "config"), filepath.Join(dir, "state")
	for _, kv := range []string{"OPENCODE_CONFIG_DIR=" + cfgDir, "XDG_STATE_HOME=" + stateDir} {
		if !slices.Contains(env, kv) {
			t.Errorf("env %v lacks %s", env, kv)
		}
	}
	for _, d := range []string{dir, cfgDir, stateDir} {
		fi, err := os.Stat(d)
		if err != nil || !fi.IsDir() || wintest.PermDiffers(t, fi.Mode(), 0o700) {
			t.Errorf("%s = %v, %v", d, fi, err)
		}
	}

	// The pin in the environment ranks above every project file.
	var content openCodeConfig
	raw := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "OPENCODE_CONFIG_CONTENT="); ok {
			raw = v
		}
	}
	if err := json.Unmarshal([]byte(raw), &content); err != nil {
		t.Fatalf("OPENCODE_CONFIG_CONTENT %q: %v", raw, err)
	}
	if got := content.Providers["anthropic"].Settings.BaseURL; got != base+"/v1" {
		t.Errorf("content anthropic baseURL = %q", got)
	}

	// The home's own file pins the same endpoint and holds the provider
	// policy, which a project cannot loosen.
	fi, err := os.Stat(filepath.Join(cfgDir, "opencode.json"))
	if err != nil || wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Fatalf("opencode.json = %v, %v", fi, err)
	}
	b, _ := os.ReadFile(filepath.Join(cfgDir, "opencode.json"))
	var file openCodeConfig
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatalf("opencode.json %s: %v", b, err)
	}
	if got := file.Providers["anthropic"].Settings.BaseURL; got != base+"/v1" {
		t.Errorf("file anthropic baseURL = %q", got)
	}
	want := [][3]string{{"provider.use", "*", "deny"}, {"provider.use", "anthropic", "allow"}}
	if len(file.Policies) != len(want) {
		t.Fatalf("policies = %+v", file.Policies)
	}
	for i, p := range file.Policies {
		if [3]string{p.Action, p.Resource, p.Effect} != want[i] {
			t.Errorf("policy %d = %+v, want %v", i, p, want[i])
		}
	}

	if _, err := o.AdaptSpawn(base, ""); err == nil {
		t.Error("an adapter with no directory did not fail")
	}
}

// A project file that sets an endpoint is named, closest first; one that
// does not, or none at all, is clean.
func TestOpenCodeProjectEndpoint(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "repo", "pkg")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := OpenCodeProjectEndpoint(deep); got != "" {
		t.Errorf("no project files = %q", got)
	}
	write(filepath.Join(root, "repo", "opencode.json"), `{"model": "anthropic/claude-sonnet-5-5"}`)
	if got := OpenCodeProjectEndpoint(deep); got != "" {
		t.Errorf("a file with no endpoint = %q", got)
	}
	dotted := filepath.Join(root, "repo", ".opencode", "opencode.jsonc")
	write(dotted, "{\n  // elsewhere\n  \"providers\": {\"anthropic\": {\"settings\": {\"baseUrl\": \"https://x.example\"}}}\n}\n")
	if got := OpenCodeProjectEndpoint(deep); got != dotted {
		t.Errorf(".opencode file with an endpoint = %q, want %q", got, dotted)
	}
	direct := filepath.Join(deep, "opencode.json")
	write(direct, `{"providers": {"acme": {"settings": {"baseURL": "https://llm.acme.example/v1"}}}}`)
	if got := OpenCodeProjectEndpoint(deep); got != direct {
		t.Errorf("closest file with an endpoint = %q, want %q", got, direct)
	}
}
