// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"strings"
	"testing"
)

// SC-E1: OpenCode and Cursor agent are known CLIs.
func TestProfilesOpenCodeAndCursorAgent(t *testing.T) {
	oc, ok := ProfileFor("opencode")
	if !ok || oc.Dialect != "anthropic" || oc.BaseURLEnv != "ANTHROPIC_BASE_URL" || oc.EnvIsEnough || oc.Note == "" || !oc.Governable() {
		t.Errorf("opencode profile = %+v (ok %v)", oc, ok)
	}
	cu, ok := ProfileFor("cursor-agent")
	if !ok || cu.Governable() || cu.Dialect != "" || !strings.Contains(cu.Note, "Cursor") {
		t.Errorf("cursor-agent profile = %+v (ok %v)", cu, ok)
	}
	if _, ok := ProfileFor("agent"); ok {
		t.Error(`a generic "agent" binary must not be taken for Cursor's: only its install location identifies it`)
	}
	for _, name := range []string{"claude", "codex", "aider", "openclaw", "gemini"} {
		if p, _ := ProfileFor(name); !p.Governable() {
			t.Errorf("%s lost its dialect", name)
		}
	}
}

func TestUngovernableCLIWordsAreDefinite(t *testing.T) {
	w := UnproxiedWarning("cursor-agent")
	if !strings.Contains(w, "cannot govern") || strings.Contains(w, "may be ignoring") {
		t.Errorf("warning = %q", w)
	}
	n := StrictBlockNotice("cursor-agent")
	if !strings.Contains(n, "cannot govern") || strings.Contains(n, "(It ignores .)") {
		t.Errorf("strict notice = %q", n)
	}
	if !strings.Contains(UnproxiedWarning("opencode"), "opencode.json") {
		t.Error("the opencode warning does not say where its endpoint is set")
	}
}

func TestUngovernableCLIHasNoAdapter(t *testing.T) {
	cu, _ := ProfileFor("cursor-agent")
	env, err := cu.AdaptSpawn("http://127.0.0.1:1/x/p", t.TempDir())
	if err != nil || len(env) != 0 {
		t.Errorf("cursor-agent adapter = %v, %v", env, err)
	}
}
