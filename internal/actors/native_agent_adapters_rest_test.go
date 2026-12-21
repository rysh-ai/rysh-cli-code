// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// ADAPTERS-REST (design 016 H, ADE-G1): pi and fx are governed through their
// adapters ([proxy] adapters = ["pi"] / ["fx"]), so strict mode starts and
// restores ##pi and ##fx with the adapter on, and refuses them without it,
// naming the switch. Muse, Kiro and Antigravity have no adapter, so neither
// one changes anything for them.
func TestStrictPiAndFxNeedTheirAdapters(t *testing.T) {
	for kind, cli := range map[string]string{nativeAgentPi: "pi", nativeAgentFx: "fx"} {
		w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
		w.cfg.Proxy.Strict = true
		if why := w.simpleAgentStrictBlock("pane-1", kind); !strings.Contains(why, "add "+cli+" to [proxy] adapters") {
			t.Errorf("##%s without its adapter: %q", kind, why)
		}
		w.cfg.Proxy.Adapters = []string{cli}
		if why := w.simpleAgentStrictBlock("pane-1", kind); why != "" {
			t.Errorf("##%s with its adapter refused: %q", kind, why)
		}
		for _, k := range []string{nativeAgentKiro, nativeAgentAntigravity, nativeAgentMuse, nativeAgentACP} {
			if w.simpleAgentStrictBlock("pane-1", k) == "" {
				t.Errorf("##%s allowed under strict by the %s adapter", k, cli)
			}
		}

		// GH-1: a login in this pane's adapter home takes the CLI around the
		// proxy, so strict refuses that pane (and only that pane) and names it.
		home := filepath.Join(w.cfg.RyshDir, "proxy-adapters", cli, "pane-a")
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		why := w.simpleAgentStrictBlock("pane-a", kind)
		if !strings.Contains(why, filepath.Join(home, "auth.json")) || !strings.Contains(why, "remove") {
			t.Errorf("##%s over a logged-in adapter home: %q", kind, why)
		}
		if why := w.simpleAgentStrictBlock("pane-b", kind); why != "" {
			t.Errorf("##%s in another pane refused for pane-a's login: %q", kind, why)
		}

		p := ansaPane{ID: "pane-a", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: kind, metaAgentCwd: "/w"}}
		d, _, _ := nativeResumePlanWith([]ansaPane{p},
			func(string) (string, error) { return "", nil },
			func(string) bool { return true }, nil,
			nativeSandboxPolicy{ProxyStrict: true, ProxyAdapted: w.cfg.Proxy.AdapterEnabled, ProxyAdapterLogin: w.proxyAdapterLogin})
		if len(d) != 1 || !strings.Contains(d[0].Command, "auth.json") {
			t.Errorf("strict restore of ##%s over a logged-in adapter home = %+v", kind, d)
		}
		p.ID = "pane-b"
		d, _, _ = nativeResumePlanWith([]ansaPane{p},
			func(string) (string, error) { return "", nil },
			func(string) bool { return true }, nil,
			nativeSandboxPolicy{ProxyStrict: true, ProxyAdapted: w.cfg.Proxy.AdapterEnabled, ProxyAdapterLogin: w.proxyAdapterLogin})
		if len(d) != 1 || !strings.Contains(d[0].Command, cli+" --continue") {
			t.Errorf("strict restore of ##%s with a clean adapter home = %+v", kind, d)
		}
	}
}

// The adapter env reaches every pane's shell, so pi and fx typed by hand in a
// proxied pane are governed too, each with a home of its own per pane.
func TestPaneShellGetsPiAndFxAdapterHomes(t *testing.T) {
	cfg := config.Config{RyshDir: t.TempDir()}
	cfg.Proxy.Adapters = []string{"pi", "fx"}
	a := &PaneActor{id: "pane-a", cfg: cfg}
	b := &PaneActor{id: "pane-b", cfg: cfg}
	envA := a.proxyAdapterEnv("http://127.0.0.1:9")
	envB := b.proxyAdapterEnv("http://127.0.0.1:9")
	for _, name := range []string{"PI_CODING_AGENT_DIR", "FX_HOME"} {
		ha, hb := adapterEnvValue(envA, name), adapterEnvValue(envB, name)
		if ha == "" || hb == "" || ha == hb {
			t.Errorf("%s: pane-a %q, pane-b %q", name, ha, hb)
		}
	}
	models, err := os.ReadFile(filepath.Join(adapterEnvValue(envA, "PI_CODING_AGENT_DIR"), "models.json"))
	if err != nil || !strings.Contains(string(models), "/gemini/pane-a/v1beta") {
		t.Errorf("pane-a pi models.json: %s, %v", models, err)
	}
	settings, err := os.ReadFile(filepath.Join(adapterEnvValue(envA, "FX_HOME"), "settings.json"))
	if err != nil || !strings.Contains(string(settings), "/anthropic/pane-a/v1") {
		t.Errorf("pane-a fx settings.json: %s, %v", settings, err)
	}
}

// ADAPTERS-REST x OPENCODE-ADAPTER: OpenCode is an adapter CLI too, and the
// daemon always passes ProxyAdapterLogin, so the login case must not hide the
// strict refusal of a project whose opencode.json points an endpoint elsewhere.
func TestStrictOpenCodeResumeKeepsTheProjectRefusalBesideAdapterLogins(t *testing.T) {
	pointed := t.TempDir()
	file := filepath.Join(pointed, "opencode.json")
	if err := os.WriteFile(file, []byte(`{"providers": {"anthropic": {"settings": {"baseURL": "https://elsewhere.example"}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	p := ansaPane{ID: "pane-a", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentOpenCode, metaAgentCwd: pointed}}
	pol := nativeSandboxPolicy{
		ProxyStrict:       true,
		ProxyAdapted:      func(b string) bool { return b == "opencode" },
		ProxyAdapterLogin: func(string, string) string { return "" },
	}
	d, _, _ := nativeResumePlanWith([]ansaPane{p}, func(string) (string, error) { return "", nil },
		func(string) bool { return true }, nil, pol)
	if len(d) != 1 || strings.Contains(d[0].Command, "exec-clean") || !strings.Contains(d[0].Command, file) {
		t.Errorf("strict restore in a pointed project, logins checked = %+v", d)
	}
}
