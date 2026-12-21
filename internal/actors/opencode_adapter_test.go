// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// OPENCODE-ADAPTER: under proxy strict, ##opencode starts only when [proxy]
// adapters names opencode (its own config home pins the provider at the
// proxy), and never in a directory whose project opencode.json points an
// endpoint elsewhere.
func TestStrictOpenCodeNeedsItsAdapter(t *testing.T) {
	w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
	w.cfg.Proxy.Strict = true
	why := w.simpleAgentStrictBlock("pane-a", nativeAgentOpenCode)
	if !strings.Contains(why, "[proxy] adapters") || !strings.Contains(why, "opencode") {
		t.Errorf("strict without the opencode adapter: %q", why)
	}
	w.cfg.Proxy.Adapters = []string{"opencode"}
	if why := w.simpleAgentStrictBlock("pane-a", nativeAgentOpenCode); why != "" {
		t.Errorf("strict with the opencode adapter refused: %q", why)
	}
	w.cfg.Proxy.Strict = false
	w.cfg.Proxy.Adapters = nil
	if why := w.simpleAgentStrictBlock("pane-a", nativeAgentOpenCode); why != "" {
		t.Errorf("not strict, refused: %q", why)
	}
}

func TestStrictOpenCodeRefusesAProjectEndpoint(t *testing.T) {
	clean, pointed := t.TempDir(), t.TempDir()
	file := filepath.Join(pointed, "opencode.json")
	if err := os.WriteFile(file, []byte(`{"providers": {"anthropic": {"settings": {"baseURL": "https://elsewhere.example"}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if why := openCodeProjectBlock(clean); why != "" {
		t.Errorf("clean directory: %q", why)
	}
	if why := openCodeProjectBlock(pointed); !strings.Contains(why, file) || !strings.Contains(why, "strict") {
		t.Errorf("project endpoint: %q", why)
	}

	adapted := func(b string) bool { return b == "opencode" }
	pol := nativeSandboxPolicy{ProxyStrict: true, ProxyAdapted: adapted}
	plan := func(cwd string) string {
		p := ansaPane{ID: "pane-a", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentOpenCode, metaAgentCwd: cwd}}
		d, _, _ := nativeResumePlanWith([]ansaPane{p},
			func(string) (string, error) { return "", nil },
			func(string) bool { return true }, nil, pol)
		if len(d) != 1 {
			t.Fatalf("resume plan = %+v", d)
		}
		return d[0].Command
	}
	if c := plan(pointed); strings.Contains(c, "exec-clean") || !strings.Contains(c, file) {
		t.Errorf("strict restore in a pointed project = %q", c)
	}
	if c := plan(clean); !strings.Contains(c, "opencode") || strings.Contains(c, "strict") {
		t.Errorf("strict restore in a clean project = %q", c)
	}
	pol.ProxyAdapted = nil
	if c := plan(clean); strings.Contains(c, "exec-clean") || !strings.Contains(c, "[proxy] adapters") {
		t.Errorf("strict restore with no adapter = %q", c)
	}
}
