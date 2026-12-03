// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// T3-1b (a): agy and kiro-cli are known, watched CLIs.
//
// agy (antigravity.google/docs/install, "Using a Gemini API key"): with
// "modelProvider": "gemini" in ~/.gemini/antigravity-cli/settings.json it
// sends model requests to the Gemini API with GEMINI_API_KEY, and
// GOOGLE_GEMINI_BASE_URL points it at "a different Gemini-compatible
// endpoint". Signed in with Google (the default) its calls go to Google. The
// settings file has no home of its own, so rysh never writes it for a pane.
//
// kiro-cli documents no endpoint setting: known and named, never governed.

func TestAgyProfileIsWatchedThroughTheGeminiDialect(t *testing.T) {
	a, ok := ProfileFor("agy")
	if !ok || a.Binary != "agy" || a.Dialect != "gemini" || a.BaseURLEnv != "GOOGLE_GEMINI_BASE_URL" ||
		a.KeyEnv != "GEMINI_API_KEY" || a.EnvIsEnough || !a.Governable() {
		t.Fatalf("agy profile = %+v (ok %v)", a, ok)
	}
	for _, want := range []string{"modelProvider", "GEMINI_API_KEY", "Google"} {
		if !strings.Contains(a.Note, want) {
			t.Errorf("note does not name %s: %q", want, a.Note)
		}
	}
	// No shell adapter: agy's settings live under the user's own HOME, and a
	// pane's shell never gets a HOME of rysh's.
	env, err := a.AdaptSpawn("http://127.0.0.1:9/gemini/p", t.TempDir())
	if err != nil || env != nil {
		t.Errorf("agy adapter = %v, %v", env, err)
	}
	if w := UnproxiedWarning("agy"); !strings.Contains(w, "GOOGLE_GEMINI_BASE_URL") || !strings.Contains(w, "modelProvider") {
		t.Errorf("warning = %q", w)
	}
}

func TestKiroCLIProfileIsKnownNotGovernable(t *testing.T) {
	k, ok := ProfileFor("kiro-cli")
	if !ok || k.Binary != "kiro-cli" || k.Governable() || k.BaseURLEnv != "" || k.Note == "" {
		t.Fatalf("kiro-cli profile = %+v (ok %v)", k, ok)
	}
	if w := UnproxiedWarning("kiro-cli"); !strings.Contains(w, "cannot govern 'kiro-cli'") {
		t.Errorf("warning = %q", w)
	}
	if s := StrictBlockNotice("kiro-cli"); !strings.Contains(s, "cannot govern it") {
		t.Errorf("strict notice = %q", s)
	}
	if _, ok := ProfileFor("kiro"); ok {
		t.Error("bare kiro (Kiro IDE) is a profile")
	}
}

// The probe runs agy headless (-p, antigravity.google/docs/cli/headless) in a
// scratch HOME whose settings pick the Gemini API key path, so it reaches the
// base URL without a Google sign-in. Only the probe gets that HOME.
func TestAgyProbeRunsInAScratchHomeOnTheKeyPath(t *testing.T) {
	a, ok := ProfileFor("agy")
	if !ok {
		t.Fatal("no agy profile")
	}
	scratch := t.TempDir()
	argv, env, err := a.ProbeCommand("/bin/agy", "http://127.0.0.1:9/gemini/p", "hi", scratch, "dummy")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(argv, " ") != "/bin/agy -p hi" {
		t.Errorf("argv = %v", argv)
	}
	for _, kv := range []string{"GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:9/gemini/p", "GEMINI_API_KEY=dummy", "HOME=" + scratch} {
		if !slices.Contains(env, kv) {
			t.Errorf("env %v lacks %s", env, kv)
		}
	}
	raw, err := os.ReadFile(filepath.Join(scratch, ".gemini", "antigravity-cli", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil || s["modelProvider"] != "gemini" {
		t.Errorf("settings = %s, %v", raw, err)
	}
}

// antigravity.google/cli/install.sh: TARGET_DIR="$HOME/.local/bin",
// BINARY_PATH="$TARGET_DIR/agy", and the binary is copied there (a real file).
// cli.kiro.dev/install: the zip installs $(zip_install_dir)/kiro-cli, that is
// $HOME/.local/bin or, with Q_INSTALL_GLOBAL, /usr/local/bin; Homebrew cask
// kiro-cli (formulae.brew.sh/api/cask/kiro-cli.json): binary
// "kirocli/bin/kiro-cli" in the staged cask.
func TestIdentifyCLI_AgyAndKiroInstallers(t *testing.T) {
	type lay struct{ root, rel, cli string }
	for _, l := range []lay{
		{"", ".local/bin/agy", "agy"},
		{"", ".local/bin/kiro-cli", "kiro-cli"},
		{"/usr/local", "bin/kiro-cli", "kiro-cli"},
		{"/opt/homebrew", "Caskroom/kiro-cli/3.7.1/kirocli/bin/kiro-cli", "kiro-cli"},
		{"/usr/local", "Caskroom/kiro-cli/3.7.1/kirocli/bin/kiro-cli", "kiro-cli"},
	} {
		home := identityHome(t, nil)
		roots, root := testRoots(t)
		base := home
		if l.root != "" {
			base = roots[l.root]
		}
		target := place(t, filepath.Join(base, l.rel))
		if got, ok := identifyCLI(target, []string{l.cli}, root); !ok || got != l.cli {
			t.Errorf("%s/%s = %q, %v", l.root, l.rel, got, ok)
		}
		// Through a link of another name: the real file decides.
		if got, ok := identifyCLI(linkAs(t, "x", target), []string{"x"}, root); !ok || got != l.cli {
			t.Errorf("%s/%s via a link = %q, %v", l.root, l.rel, got, ok)
		}
	}
	for _, l := range []lay{
		{"", ".local/bin/agy.tmp", ""},
		{"", ".local/bin/kiro", ""},
		{"", ".local/share/agy", ""},
		{"/opt/homebrew", "Caskroom/kiro-cli/3.7.1/kiro-cli", ""},
		{"/opt/homebrew", "Caskroom/other/3.7.1/kirocli/bin/kiro-cli", ""},
		{"/opt/homebrew", "bin/kiro-cli", ""},
	} {
		home := identityHome(t, nil)
		roots, root := testRoots(t)
		base := home
		if l.root != "" {
			base = roots[l.root]
		}
		target := place(t, filepath.Join(base, l.rel))
		if got, ok := identifyCLI(target, []string{"agy"}, root); ok {
			t.Errorf("%s/%s identified as %q", l.root, l.rel, got)
		}
	}
}

// A proxied pane's shell gets every base-URL name rysh routes, agy's
// GOOGLE_GEMINI_BASE_URL beside GEMINI_BASE_URL on the same gemini route.
func TestPaneBaseURLEnvRoutesAgyToTheGeminiDialect(t *testing.T) {
	got := PaneBaseURLEnv("http://127.0.0.1:9", "pane-1")
	want := []string{
		"ANTHROPIC_BASE_URL=http://127.0.0.1:9/anthropic/pane-1",
		"OPENAI_BASE_URL=http://127.0.0.1:9/openai/pane-1",
		"GEMINI_BASE_URL=http://127.0.0.1:9/gemini/pane-1",
		"GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:9/gemini/pane-1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("pane env = %v, want %v", got, want)
	}
}
