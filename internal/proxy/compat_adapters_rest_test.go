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

// ADAPTERS-REST (design 016 H, ADE-G1): pi and fx get an adapter, each through
// the one home variable its vendor documents.
//
// Pi (github.com/earendil-works/pi, packages/coding-agent docs, read
// 2026-12-07T00:13Z): PI_CODING_AGENT_DIR sets the agent directory (default
// ~/.pi/agent), which holds models.json and auth.json ("Saved API keys and
// OAuth credentials"); "To route a built-in provider through a proxy, set only
// its baseUrl". The built-in base URLs (npm @earendil-works/pi-ai 1.8.0,
// dist/providers/data/*.json): anthropic https://api.anthropic.com, openai
// https://api.openai.com/v1, google https://generativelanguage.googleapis.com/v1beta,
// xai https://api.x.ai/v1.
//
// fx (fx.sh/llms-full.txt, read 2026-12-07T00:14Z): FX_HOME is used "in place
// of ~/.fx for settings, sessions, and everything else"; FX_PROVIDER selects
// "a built-in provider or custom connection for this process"; a custom
// connection with "protocol": "anthropic-messages" sends to {base_url}/messages;
// FX_DISABLE_KEYCHAIN=1 keeps Vercel and Google sign-ins out of the macOS
// Keychain (files in the fx folder instead), and on Linux the Vercel login is
// auth.json in that folder.

func TestPiProfileIsGovernedByAdapterOnly(t *testing.T) {
	p, ok := ProfileFor("pi")
	if !ok || p.Binary != "pi" || p.Dialect != "anthropic" || p.EnvIsEnough || !p.Governable() || p.Note == "" {
		t.Fatalf("pi profile = %+v (ok %v)", p, ok)
	}
	if !strings.Contains(p.Note, "/login") || !strings.Contains(p.Note, "models.json") {
		t.Errorf("note does not say how pi escapes and what the adapter pins: %q", p.Note)
	}
}

func TestFxProfileIsGovernedByAdapterOnly(t *testing.T) {
	p, ok := ProfileFor("fx")
	if !ok || p.Binary != "fx" || p.Dialect != "anthropic" || p.EnvIsEnough || !p.Governable() || p.Note == "" {
		t.Fatalf("fx profile = %+v (ok %v)", p, ok)
	}
	if !strings.Contains(p.Note, "fx login") || !strings.Contains(p.Note, "--provider") {
		t.Errorf("note does not say how fx escapes: %q", p.Note)
	}
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, b)
	}
	fi, err := os.Stat(path)
	if err != nil || wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Errorf("%s mode = %v, %v", path, fi, err)
	}
}

func homeHolds(t *testing.T, dir string, want ...string) {
	t.Helper()
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() || wintest.PermDiffers(t, fi.Mode(), 0o700) {
		t.Fatalf("home = %v, %v", fi, err)
	}
	ents, _ := os.ReadDir(dir)
	var got []string
	for _, e := range ents {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, want) {
		t.Errorf("home holds %v, want only %v", got, want)
	}
}

// The adapter's agent directory holds only a models.json that moves every
// provider rysh routes to this pane's route on the proxy, and no auth.json,
// so pi has no saved login to take it elsewhere.
func TestPiAdapterPinsEveryRoutedProviderAtThePaneRoutes(t *testing.T) {
	p, _ := ProfileFor("pi")
	dir := filepath.Join(t.TempDir(), "pi")
	env, err := p.AdaptSpawn("http://127.0.0.1:9/anthropic/pane-1", dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"PI_CODING_AGENT_DIR=" + dir}; !slices.Equal(env, want) {
		t.Errorf("env = %v, want %v", env, want)
	}
	homeHolds(t, dir, "models.json")
	var m struct {
		Providers map[string]map[string]any `json:"providers"`
	}
	readJSON(t, filepath.Join(dir, "models.json"), &m)
	want := map[string]string{
		"anthropic": "http://127.0.0.1:9/anthropic/pane-1",
		"openai":    "http://127.0.0.1:9/openai/pane-1/v1",
		"google":    "http://127.0.0.1:9/gemini/pane-1/v1beta",
		"xai":       "http://127.0.0.1:9/xai/pane-1/v1",
	}
	if len(m.Providers) != len(want) {
		t.Errorf("providers = %v, want %v", m.Providers, want)
	}
	for id, url := range want {
		got := m.Providers[id]
		// Only the base URL: the models and the key pi resolves stay its own.
		if len(got) != 1 || got["baseUrl"] != url {
			t.Errorf("provider %s = %v, want only baseUrl %s", id, got, url)
		}
	}
	if _, err := p.AdaptSpawn("http://x", ""); err == nil {
		t.Error("an adapter with no directory did not fail")
	}
	// A base that is not an anthropic pane route cannot be turned into the
	// other routes; the adapter refuses it rather than guess.
	if _, err := p.AdaptSpawn("http://127.0.0.1:9/openai/pane-1", filepath.Join(t.TempDir(), "pi")); err == nil {
		t.Error("a base that is not the anthropic route was taken")
	}
}

// fx gets its own folder with one connection at the proxy, selected for the
// process, and the Keychain switched off so no Vercel or Google sign-in from
// it reaches this fx.
func TestFxAdapterSelectsItsOwnConnectionAtTheProxy(t *testing.T) {
	p, _ := ProfileFor("fx")
	dir := filepath.Join(t.TempDir(), "fx")
	env, err := p.AdaptSpawn("http://127.0.0.1:9/anthropic/pane-1", dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"FX_HOME=" + dir, "FX_PROVIDER=rysh", "FX_DISABLE_KEYCHAIN=1"}
	if !slices.Equal(env, want) {
		t.Errorf("env = %v, want %v", env, want)
	}
	homeHolds(t, dir, "settings.json")
	var s struct {
		Provider  string `json:"provider"`
		Providers map[string]struct {
			Protocol string `json:"protocol"`
			BaseURL  string `json:"base_url"`
			Auth     struct {
				Type string `json:"type"`
			} `json:"auth"`
			Headers     map[string]struct{ Env string } `json:"headers"`
			FetchModels bool                            `json:"fetch_models"`
		} `json:"providers"`
	}
	readJSON(t, filepath.Join(dir, "settings.json"), &s)
	c, ok := s.Providers["rysh"]
	if s.Provider != "rysh" || !ok || len(s.Providers) != 1 {
		t.Fatalf("settings = %+v", s)
	}
	if c.Protocol != "anthropic-messages" || c.BaseURL != "http://127.0.0.1:9/anthropic/pane-1/v1" || c.Auth.Type != "none" || !c.FetchModels {
		t.Errorf("connection = %+v", c)
	}
	// The key is read by NAME when a request is sent; no value is written.
	if len(c.Headers) != 1 || c.Headers["x-api-key"].Env != "ANTHROPIC_API_KEY" {
		t.Errorf("headers = %+v", c.Headers)
	}
	if _, err := p.AdaptSpawn("http://x", ""); err == nil {
		t.Error("an adapter with no directory did not fail")
	}
}

// GH-1 for the new adapters: pi keeps its login as auth.json in its agent
// directory, fx keeps its Linux Vercel login as auth.json in its folder.
func TestPiAndFxAdaptersRefuseAHomeHoldingALogin(t *testing.T) {
	for _, name := range []string{"pi", "fx"} {
		p, _ := ProfileFor(name)
		dir := t.TempDir()
		if _, err := p.AdaptSpawn("http://127.0.0.1:9/anthropic/p", dir); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		login := filepath.Join(dir, "auth.json")
		if err := os.WriteFile(login, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := p.AdapterLogin(dir); got != login {
			t.Errorf("%s: auth.json is not a login: %q", name, got)
		}
		env, err := p.AdaptSpawn("http://127.0.0.1:9/anthropic/p", dir)
		if err == nil || len(env) != 0 || !strings.Contains(err.Error(), login) {
			t.Errorf("%s: adapter over a login = %v, %v", name, env, err)
		}
	}
}

func TestPiAndFxProbesAreOneShot(t *testing.T) {
	for _, c := range []struct{ name, bin, argv, home string }{
		{"pi", "/bin/pi", "/bin/pi --print hi", "PI_CODING_AGENT_DIR="},
		{"fx", "/bin/fx", "/bin/fx ask hi", "FX_HOME="},
	} {
		p, _ := ProfileFor(c.name)
		scratch := t.TempDir()
		argv, env, err := p.ProbeCommand(c.bin, "http://127.0.0.1:9/anthropic/p", "hi", scratch, "dummy")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if strings.Join(argv, " ") != c.argv {
			t.Errorf("%s argv = %v", c.name, argv)
		}
		for _, kv := range []string{"ANTHROPIC_API_KEY=dummy", c.home + scratch} {
			if !slices.Contains(env, kv) {
				t.Errorf("%s env %v lacks %s", c.name, env, kv)
			}
		}
		for _, kv := range env {
			if strings.HasPrefix(kv, "=") {
				t.Errorf("%s env has a nameless entry %q", c.name, kv)
			}
		}
	}
}

// fx.sh/setup.sh: BIN_DIR="${FX_INSTALL_DIR:-$HOME/.local/bin}", and the
// native binary is moved there (mv "$TMP_DIR/fx" "$BIN_DIR/fx").
// pi.dev/install.sh: the managed install is "${PI_CODING_AGENT_DIR:-$HOME/.pi/agent}/install"
// with releases in releases/<version>, each an npm tree whose
// node_modules/.bin/pi runs the package's "bin": {"pi": "dist/bundle/cli.js"}
// (registry.npmjs.org/@earendil-works/pi-coding-agent/latest, 1.8.0); the
// legacy path is a plain npm global install, by default in ~/.local.
func TestIdentifyCLI_PiAndFxInstallers(t *testing.T) {
	const piRel = "node_modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js"
	for _, l := range []installLayout{
		{"fx installer", "", ".local/bin/fx", "fx", false, ""},
		{"pi managed install", "", ".pi/agent/install/releases/1.8.0/" + piRel, "pi", true, "node"},
		{"pi npm, user prefix", "", ".local/lib/" + piRel, "pi", true, "node"},
		{"pi npm, default prefix", "/usr/local", "lib/" + piRel, "pi", true, "node"},
		{"pi npm, nvm", "", ".nvm/versions/node/v24.1.0/lib/" + piRel, "pi", true, "node"},
	} {
		t.Run(l.name, func(t *testing.T) {
			home := identityHome(t, nil)
			roots, root := testRoots(t)
			target := l.lay(t, home, roots)
			if got, ok := identifyThroughLink(t, l, target, root); !ok || got != l.cli {
				t.Fatalf("identified as %q, %v; want %q", got, ok, l.cli)
			}
		})
	}
	for _, l := range []installLayout{
		{"fx elsewhere", "", ".local/share/fx", "fx", false, ""},
		{"pi staging", "", ".pi/agent/install/staging/install-1-2/" + piRel, "pi", true, "node"},
		{"pi other package", "", ".local/lib/node_modules/other/dist/bundle/cli.js", "pi", true, "node"},
	} {
		home := identityHome(t, nil)
		roots, root := testRoots(t)
		target := l.lay(t, home, roots)
		if got, ok := identifyThroughLink(t, l, target, root); ok {
			t.Errorf("%s identified as %q", l.name, got)
		}
	}
}
