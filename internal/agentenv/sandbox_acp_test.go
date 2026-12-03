// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T3 (b1): `exec-clean --agent acp --sandbox` runs an ACP agent in a home of
// its own, one per profile and agent binary: an ACP agent is not one rysh
// knows, so it never shares the profile home that a sandboxed claude or codex
// keeps its config and conversations in, nor another ACP agent's home.
func TestMainSandboxACPGetsItsOwnEmptyHome(t *testing.T) {
	ws, rysh := sandboxFixture(t, "docker")
	home := filepath.Dir(ws)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(home, ".claude", "CLAUDE.md"), []byte("# a"), 0o600)
	for cmd, base := range map[string]string{"kiro-cli": "kiro-cli", "/opt/agy/bin/agy": "agy"} {
		var c capturedExec
		var stderr bytes.Buffer
		rc := Main([]string{"--agent", "acp", "--sandbox", "box", "--rysh-dir", rysh, "--workspace", ws, "--", cmd, "acp"},
			sandboxEnvFixture, &bytes.Buffer{}, &stderr, c.fn)
		if rc != 0 || !c.called {
			t.Fatalf("%s: rc=%d called=%v stderr=%s", cmd, rc, c.called, stderr.String())
		}
		own := filepath.Join(rysh, "sandbox", "acp-homes", "box", base)
		argv := strings.Join(c.argv, " ")
		if !strings.Contains(argv, "-e HOME="+own) || !strings.Contains(argv, "local/agent:1 "+cmd+" acp") {
			t.Errorf("%s argv = %s", cmd, argv)
		}
		ents, err := os.ReadDir(own)
		if err != nil {
			t.Fatalf("%s home: %v", cmd, err)
		}
		for _, e := range ents {
			if e.Name() != ".rysh-acp" {
				t.Errorf("%s home holds %s", cmd, e.Name())
			}
		}
		if ents, _ := os.ReadDir(filepath.Join(own, ".rysh-acp")); len(ents) != 0 {
			t.Errorf("%s: something was copied into the ACP home: %v", cmd, ents)
		}
	}
	if _, err := os.Stat(filepath.Join(rysh, "sandbox", "homes", "box")); err == nil {
		t.Error("an ACP launch prepared the shared profile home")
	}
}

// The agent's name becomes a directory, so a name that is not a plain file
// name is refused, and nothing starts.
func TestMainSandboxACPRefusesAnOddAgentName(t *testing.T) {
	for _, cmd := range []string{"..", ".hidden", "kiro cli", "a\x1b[2Jb", ""} {
		ws, rysh := sandboxFixture(t, "docker")
		var c capturedExec
		var stderr bytes.Buffer
		rc := Main([]string{"--agent", "acp", "--sandbox", "box", "--rysh-dir", rysh, "--workspace", ws, "--", cmd, "acp"},
			sandboxEnvFixture, &bytes.Buffer{}, &stderr, c.fn)
		if rc != sandboxExitCode || c.called || !strings.Contains(stderr.String(), "not started") {
			t.Errorf("%q: rc=%d called=%v stderr=%s", cmd, rc, c.called, stderr.String())
		}
		if _, err := os.Stat(filepath.Join(rysh, "sandbox", "acp-homes")); err == nil {
			t.Errorf("%q: a home was created", cmd)
		}
	}
}
