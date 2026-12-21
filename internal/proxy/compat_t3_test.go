// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// T3-1 (a): grok is governed through its own GROK_HOME and its API-key
// endpoint. docs.x.ai/build/settings/reference: GROK_HOME (~/.grok) is the
// "home for config, auth, sessions"; XAI_API_KEY is the key "when not using
// browser/session login"; GROK_XAI_API_BASE_URL (default https://api.x.ai/v1)
// is the "xAI API base for API-key auth".

func TestXAIDialectIsOpenAIShapedAtXAI(t *testing.T) {
	d := lookupDialect("xai")
	if d.Name() != "xai" || d.Upstream() != "https://api.x.ai" {
		t.Fatalf("xai dialect = %q at %q", d.Name(), d.Upstream())
	}
	if DefaultUpstreams()["xai"] != "https://api.x.ai" {
		t.Error("xai is not a default upstream")
	}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("x-api-key", "caller")
	d.ApplyAuth(req, "held")
	if req.Header.Get("Authorization") != "Bearer held" || req.Header.Get("x-api-key") != "" {
		t.Errorf("auth headers = %v", req.Header)
	}
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(d.ErrorBody(429, "slow down"), &e); err != nil || e.Error.Code != "rate_limit_exceeded" {
		t.Errorf("error body = %+v, %v", e, err)
	}
}

// xAI documents no stream_options, so the body goes up as grok sent it.
func TestXAIDialectLeavesTheBodyAlone(t *testing.T) {
	body := []byte(`{"model":"grok-4","stream":true,"messages":[]}`)
	if got := lookupDialect("xai").AdaptRequestBody("v1/chat/completions", body); !bytes.Equal(got, body) {
		t.Errorf("body = %s", got)
	}
}

func TestGrokProfileIsGovernedByAdapterOnly(t *testing.T) {
	g, ok := ProfileFor("grok")
	if !ok || g.Dialect != "xai" || g.BaseURLEnv != "GROK_XAI_API_BASE_URL" || g.KeyEnv != "XAI_API_KEY" || g.EnvIsEnough || !g.Governable() || g.Note == "" {
		t.Fatalf("grok profile = %+v (ok %v)", g, ok)
	}
	if !strings.Contains(g.Note, "grok login") {
		t.Errorf("note does not say a login escapes: %q", g.Note)
	}
}

// The adapter's home holds nothing: with no auth.json grok has no session
// login, so API-key auth at the proxy is its only path.
func TestGrokAdapterGivesAnEmptyOwnHome(t *testing.T) {
	g, _ := ProfileFor("grok")
	dir := filepath.Join(t.TempDir(), "grok")
	env, err := g.AdaptSpawn("http://127.0.0.1:9/xai/pane-1", dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"GROK_HOME=" + dir, "GROK_XAI_API_BASE_URL=http://127.0.0.1:9/xai/pane-1/v1"}
	if !slices.Equal(env, want) {
		t.Errorf("env = %v, want %v", env, want)
	}
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() || wintest.PermDiffers(t, fi.Mode(), 0o700) {
		t.Fatalf("home = %v, %v", fi, err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("home is not empty: %v", ents)
	}
	if _, err := g.AdaptSpawn("http://x", ""); err == nil {
		t.Error("an adapter with no directory did not fail")
	}
}

func TestGrokProbeIsHeadlessInItsOwnHome(t *testing.T) {
	g, _ := ProfileFor("grok")
	scratch := t.TempDir()
	argv, env, err := g.ProbeCommand("/bin/grok", "http://127.0.0.1:9/xai/p", "hi", scratch, "dummy")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(argv, " ") != "/bin/grok -p hi" {
		t.Errorf("argv = %v", argv)
	}
	for _, kv := range []string{"XAI_API_KEY=dummy", "GROK_HOME=" + scratch} {
		if !slices.Contains(env, kv) {
			t.Errorf("env %v lacks %s", env, kv)
		}
	}
}

// x.ai/cli/install.sh: binary_path="$DOWNLOAD_DIR/grok-$platform" with
// DOWNLOAD_DIR="$HOME/.grok/downloads", platform "${os}-${arch}", os macos or
// linux, arch x86_64 or aarch64; $BIN_DIR/grok and $BIN_DIR/agent link to it.
func TestIdentifyCLI_GrokInstaller(t *testing.T) {
	for _, plat := range []string{"macos-aarch64", "macos-x86_64", "linux-x86_64", "linux-aarch64"} {
		home := identityHome(t, nil)
		_, root := testRoots(t)
		target := place(t, filepath.Join(home, ".grok", "downloads", "grok-"+plat))
		for _, name := range []string{"grok", "agent"} {
			if got, ok := identifyCLI(linkAs(t, name, target), []string{name}, root); !ok || got != "grok" {
				t.Errorf("%s via %s = %q, %v", plat, name, got, ok)
			}
		}
	}
	home := identityHome(t, nil)
	_, root := testRoots(t)
	for _, rel := range []string{"grok-macos-aarch64.tmp.123", "grok", "other"} {
		target := place(t, filepath.Join(home, ".grok", "downloads", rel))
		if got, ok := identifyCLI(linkAs(t, "grok", target), []string{"grok"}, root); ok {
			t.Errorf("%s identified as %q", rel, got)
		}
	}
}

// GH-1 (security-lead ledger 1086): a login in an adapter's home takes the CLI
// around the proxy, so the adapter names it and refuses that home. grok and
// codex both keep their login as auth.json in their home.
func TestAdapterRefusesAHomeHoldingALogin(t *testing.T) {
	for _, name := range []string{"grok", "codex"} {
		p, _ := ProfileFor(name)
		dir := t.TempDir()
		if got := p.AdapterLogin(dir); got != "" {
			t.Errorf("%s: empty home reports a login %q", name, got)
		}
		if _, err := p.AdaptSpawn("http://127.0.0.1:9/x/p", dir); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		login := filepath.Join(dir, "auth.json")
		if err := os.Symlink(filepath.Join(dir, "elsewhere"), login); err != nil {
			t.Fatal(err)
		}
		if got := p.AdapterLogin(dir); got != login {
			t.Errorf("%s: a dangling auth.json link is not a login: %q", name, got)
		}
		env, err := p.AdaptSpawn("http://127.0.0.1:9/x/p", dir)
		if err == nil || len(env) != 0 || !strings.Contains(err.Error(), login) || !strings.Contains(err.Error(), "remove") {
			t.Errorf("%s: adapter over a login = %v, %v", name, env, err)
		}
	}
	cu, _ := ProfileFor("cursor-agent")
	if cu.AdapterLogin(t.TempDir()) != "" {
		t.Error("a CLI with no adapter reports a login")
	}
}
