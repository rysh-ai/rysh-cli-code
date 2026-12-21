// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// KIRO-GOV (ADAPTERS-REST part 2): kiro-cli sends its model calls to Kiro's
// service, so rysh governs the pane as it does Cursor's. exec-clean --agent
// kiro --sandbox gives it a sandbox home whose ~/.kiro/hooks/ (loaded by Kiro
// CLI V3 in every workspace) holds a PreToolUse hook that runs `rysh hook
// emit` before every shell command, against a rules snapshot the agent can
// read but not change.

func TestMainSandboxKiroGovernsItsShell(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("uses the real macOS backend's Prepare (nothing is executed)")
	}
	ws, rysh, agent := cursorFixture(t)
	var c capturedExec
	var stderr bytes.Buffer
	rc := Main([]string{"--agent", "kiro", "--sandbox", "m", "--rysh-dir", rysh, "--workspace", ws, "--", agent},
		cursorEnv, &bytes.Buffer{}, &stderr, c.fn)
	if rc != 0 || !c.called {
		t.Fatalf("rc=%d called=%v stderr=%s", rc, c.called, stderr.String())
	}
	home := filepath.Join(rysh, "sandbox", "homes", "m")
	gate := filepath.Join(home, ".rysh-gate")
	hookFile := filepath.Join(home, ".kiro", "hooks", "rysh-gate.json")

	data, err := os.ReadFile(hookFile)
	if err != nil {
		t.Fatalf("no rysh hook in the sandbox home's ~/.kiro/hooks: %v", err)
	}
	var doc struct {
		Version string `json:"version"`
		Hooks   []struct {
			Trigger string `json:"trigger"`
			Action  struct {
				Command string `json:"command"`
			} `json:"action"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || doc.Version != "v1" || len(doc.Hooks) != 1 {
		t.Fatalf("hook file (%v) = %s", err, data)
	}
	want := quoteAnyShell(Binary()) + " hook emit --gate-dir " + quoteAnyShell(gate) + " --event kiroPreToolUse"
	if doc.Hooks[0].Trigger != "PreToolUse" || doc.Hooks[0].Action.Command != want {
		t.Errorf("hook = %+v, want command %q", doc.Hooks[0], want)
	}
	if got, err := os.ReadFile(filepath.Join(gate, "shell-rules.json")); err != nil || !strings.Contains(string(got), "*rm -rf*") {
		t.Errorf("gate shell rules = %q, %v", got, err)
	}

	prof := strings.Join(c.argv, "\n")
	allowHome := strings.Index(prof, `(allow file-read* file-read-data file-write* (subpath "`+home+`"))`)
	if allowHome < 0 {
		t.Fatalf("no home allow in the profile:\n%s", prof)
	}
	for _, p := range []string{gate, hookFile, filepath.Join(home, ".kiro", "hooks"), filepath.Join(home, ".kiro")} {
		i := strings.LastIndex(prof, `"`+p+`")`)
		line := ""
		if i >= 0 {
			line = prof[strings.LastIndex(prof[:i], "\n")+1 : i]
		}
		if i < allowHome || !strings.HasPrefix(line, "(deny file-write*") {
			t.Errorf("%s is not write-denied after the home allow:\n%s", p, prof)
		}
	}
	if !strings.Contains(prof, `(literal "`+Binary()+`")`) {
		t.Errorf("the rysh binary the hook runs is not readable in the sandbox:\n%s", prof)
	}
}

// A symlinked ~/.kiro/hooks in the sandbox home would put the hook where the
// agent can change it: refused, nothing started.
func TestMainSandboxKiroRefusesASymlinkedHooksDir(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("uses the real macOS backend's Prepare (nothing is executed)")
	}
	ws, rysh, agent := cursorFixture(t)
	kiro := filepath.Join(rysh, "sandbox", "homes", "m", ".kiro")
	if err := os.MkdirAll(kiro, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ws, filepath.Join(kiro, "hooks")); err != nil {
		t.Fatal(err)
	}
	var c capturedExec
	var stderr bytes.Buffer
	rc := Main([]string{"--agent", "kiro", "--sandbox", "m", "--rysh-dir", rysh, "--workspace", ws, "--", agent}, cursorEnv, &bytes.Buffer{}, &stderr, c.fn)
	if rc != sandboxExitCode || c.called {
		t.Errorf("symlinked hooks dir: rc=%d called=%v stderr=%s", rc, c.called, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(ws, "rysh-gate.json")); err == nil {
		t.Errorf("the hook was written through the symlink into the workspace")
	}
}

func TestMainSandboxKiroRefusals(t *testing.T) {
	ws, rysh, agent := cursorFixture(t)
	if err := os.Remove(filepath.Join(rysh, "sandbox", "shell-rules.json")); err != nil {
		t.Fatal(err)
	}
	var c capturedExec
	var stderr bytes.Buffer
	if runtime.GOOS == "darwin" {
		rc := Main([]string{"--agent", "kiro", "--sandbox", "m", "--rysh-dir", rysh, "--workspace", ws, "--", agent}, cursorEnv, &bytes.Buffer{}, &stderr, c.fn)
		if rc != sandboxExitCode || c.called || !strings.Contains(stderr.String(), "shell rules") {
			t.Errorf("no published shell rules: rc=%d called=%v stderr=%s", rc, c.called, stderr.String())
		}
	}
	stderr.Reset()
	rc := Main([]string{"--agent", "kiro", "--sandbox", "box", "--rysh-dir", rysh, "--workspace", ws, "--", agent}, cursorEnv, &bytes.Buffer{}, &stderr, c.fn)
	if rc != sandboxExitCode || c.called || !strings.Contains(stderr.String(), "macos") {
		t.Errorf("container profile: rc=%d called=%v stderr=%s", rc, c.called, stderr.String())
	}
}

// claude, codex and a governed Cursor pane share the profile's home with a
// governed Kiro pane: none of them can change its hook either.
func TestMainSandboxSharedHomeKeepsKiroHookReadOnly(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("uses the real macOS backend's Prepare (nothing is executed)")
	}
	for _, kind := range []string{"claude", "codex", "cursor"} {
		ws, rysh, agent := cursorFixture(t)
		env := append(append([]string(nil), sandboxEnvFixture...), "OPENAI_BASE_URL=http://127.0.0.1:1/v1")
		var c capturedExec
		var stderr bytes.Buffer
		rc := Main([]string{"--agent", kind, "--sandbox", "m", "--rysh-dir", rysh, "--workspace", ws, "--", agent}, env, &bytes.Buffer{}, &stderr, c.fn)
		if rc != 0 || !c.called {
			t.Fatalf("%s: rc=%d called=%v stderr=%s", kind, rc, c.called, stderr.String())
		}
		home := filepath.Join(rysh, "sandbox", "homes", "m")
		prof := strings.Join(c.argv, "\n")
		allowHome := strings.Index(prof, `(allow file-read* file-read-data file-write* (subpath "`+home+`"))`)
		for _, p := range []string{filepath.Join(home, ".kiro", "hooks", "rysh-gate.json"), filepath.Join(home, ".kiro", "hooks"), filepath.Join(home, ".kiro")} {
			i := strings.LastIndex(prof, `"`+p+`")`)
			line := ""
			if i >= 0 {
				line = prof[strings.LastIndex(prof[:i], "\n")+1 : i]
			}
			if allowHome < 0 || i < allowHome || !strings.HasPrefix(line, "(deny file-write*") {
				t.Errorf("%s: %s is not write-denied after the home allow:\n%s", kind, p, prof)
			}
		}
	}
}
