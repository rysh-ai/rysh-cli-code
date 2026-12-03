// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

func adapterEnvValue(env []string, name string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}
	return ""
}

// GH-1: each pane gets its own adapter home. Shared, one grok login in any
// pane took every later adapted grok pane around the proxy, and the codex
// config pinned the pane id of whichever pane spawned last, so codex in an
// earlier pane was metered and capped as the later one.
func TestEachPaneGetsItsOwnAdapterHome(t *testing.T) {
	cfg := config.Config{RyshDir: t.TempDir()}
	cfg.Proxy.Adapters = []string{"codex", "grok"}
	a := &PaneActor{id: "pane-a", cfg: cfg}
	b := &PaneActor{id: "pane-b", cfg: cfg}
	envA := a.proxyAdapterEnv("http://127.0.0.1:9")
	envB := b.proxyAdapterEnv("http://127.0.0.1:9")
	for _, name := range []string{"CODEX_HOME", "GROK_HOME"} {
		ha, hb := adapterEnvValue(envA, name), adapterEnvValue(envB, name)
		if ha == "" || hb == "" || ha == hb {
			t.Errorf("%s: pane-a %q, pane-b %q", name, ha, hb)
		}
	}
	cfgA, err := os.ReadFile(filepath.Join(adapterEnvValue(envA, "CODEX_HOME"), "config.toml"))
	if err != nil || !strings.Contains(string(cfgA), "/openai/pane-a/v1") {
		t.Errorf("pane-a codex config after pane-b spawned: %s, %v", cfgA, err)
	}
	if bad := (&PaneActor{id: "../x", cfg: cfg}).proxyAdapterEnv("http://127.0.0.1:9"); len(bad) != 0 {
		t.Errorf("a pane id that is not a plain name got adapter env %v", bad)
	}
}

// GH-1: strict refuses ##grok in a pane whose adapter home holds a grok
// login, and says which file to remove.
func TestStrictGrokRefusesALoggedInAdapterHome(t *testing.T) {
	w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
	w.cfg.Proxy.Strict = true
	w.cfg.Proxy.Adapters = []string{"grok"}
	if why := w.simpleAgentStrictBlock("pane-a", nativeAgentGrok); why != "" {
		t.Fatalf("clean adapter home refused: %q", why)
	}
	home := filepath.Join(w.cfg.RyshDir, "proxy-adapters", "grok", "pane-a")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	why := w.simpleAgentStrictBlock("pane-a", nativeAgentGrok)
	if !strings.Contains(why, filepath.Join(home, "auth.json")) || !strings.Contains(why, "remove") {
		t.Errorf("logged-in adapter home: %q", why)
	}
	if why := w.simpleAgentStrictBlock("pane-b", nativeAgentGrok); why != "" {
		t.Errorf("another pane refused for pane-a's login: %q", why)
	}

	p := ansaPane{ID: "pane-a", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentGrok, metaAgentCwd: "/w"}}
	d, _, _ := nativeResumePlanWith([]ansaPane{p},
		func(string) (string, error) { return "", nil },
		func(string) bool { return true }, nil,
		nativeSandboxPolicy{ProxyStrict: true, ProxyAdapted: w.cfg.Proxy.AdapterEnabled, ProxyAdapterLogin: w.proxyAdapterLogin})
	if len(d) != 1 || strings.Contains(d[0].Command, "exec-clean") || !strings.Contains(d[0].Command, "auth.json") {
		t.Errorf("strict restore over a logged-in adapter home = %+v", d)
	}
}
