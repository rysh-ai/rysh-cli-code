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

// CURSOR-GOV (new_roadmap/16 ADE-G1): Cursor's agent sends its model calls to
// Cursor, so rysh governs the pane instead. exec-clean --agent cursor
// --sandbox gives it a sandbox home whose ~/.cursor/hooks.json runs
// `rysh hook emit` before every shell command, against a snapshot of the
// workspace's shell rules that the agent can read but not change.

// cursorFixture is sandboxFixture with a macOS profile (network on: Cursor's
// model calls go to Cursor), the published shell rules and a stand-in agent
// outside the home.
func cursorFixture(t *testing.T) (ws, rysh, agent string) {
	t.Helper()
	ws, rysh = sandboxFixture(t, "sandbox-exec", "docker")
	sandboxDeps.GOOS = "darwin"
	if err := os.WriteFile(filepath.Join(rysh, "sandbox.yaml"), []byte("profiles:\n  m:\n    backend: macos\n  box:\n    backend: container\n    image: local/agent:1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rysh, "sandbox", "shell-rules.json"), []byte(`{"version":1,"bash_deny":["*rm -rf*"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(filepath.Dir(filepath.Dir(ws)), "bin")
	agent = filepath.Join(bin, "cursor-agent")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agent, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return ws, rysh, agent
}

var cursorEnv = []string{"PATH=/usr/bin:/bin", "TERM=xterm", "RYSH_SESSION=s1"}

func TestMainSandboxCursorGovernsItsShell(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("uses the real macOS backend's Prepare (nothing is executed)")
	}
	ws, rysh, agent := cursorFixture(t)
	var c capturedExec
	var stderr bytes.Buffer
	rc := Main([]string{"--agent", "cursor", "--sandbox", "m", "--rysh-dir", rysh, "--workspace", ws, "--", agent},
		cursorEnv, &bytes.Buffer{}, &stderr, c.fn)
	if rc != 0 || !c.called {
		t.Fatalf("rc=%d called=%v stderr=%s", rc, c.called, stderr.String())
	}
	home := filepath.Join(rysh, "sandbox", "homes", "m")
	gate := filepath.Join(home, ".rysh-gate")

	// Cursor reads $HOME/.cursor/hooks.json: the sandbox home's.
	data, err := os.ReadFile(filepath.Join(home, ".cursor", "hooks.json"))
	if err != nil {
		t.Fatalf("no hooks.json in the sandbox home: %v", err)
	}
	var hj struct {
		Version int `json:"version"`
		Hooks   map[string][]struct {
			Command    string `json:"command"`
			FailClosed bool   `json:"failClosed"`
			Timeout    int    `json:"timeout"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &hj); err != nil {
		t.Fatalf("hooks.json: %v\n%s", err, data)
	}
	sh := hj.Hooks["beforeShellExecution"]
	if hj.Version != 1 || len(sh) != 1 {
		t.Fatalf("hooks.json = %s", data)
	}
	want := quoteAnyShell(Binary()) + " hook emit --gate-dir " + quoteAnyShell(gate) + " --event beforeShellExecution"
	if sh[0].Command != want || !sh[0].FailClosed || sh[0].Timeout <= 0 {
		t.Errorf("beforeShellExecution hook = %+v, want command %q, failClosed, a timeout", sh[0], want)
	}

	// The snapshot the hook reads.
	if got, err := os.ReadFile(filepath.Join(gate, "shell-rules.json")); err != nil || !strings.Contains(string(got), "*rm -rf*") {
		t.Errorf("gate shell rules = %q, %v", got, err)
	}

	// The agent can read the hook and its rules but not change them, and can
	// run the rysh binary the hook names.
	prof := strings.Join(c.argv, "\n")
	allowHome := strings.Index(prof, `(allow file-read* file-read-data file-write* (subpath "`+home+`"))`)
	if allowHome < 0 {
		t.Fatalf("no home allow in the profile:\n%s", prof)
	}
	for _, p := range []string{gate, filepath.Join(home, ".cursor", "hooks.json"), filepath.Join(home, ".cursor")} {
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

// Fail closed: no published shell rules, or a backend whose agent could not
// run the hook, start nothing.
func TestMainSandboxCursorRefusals(t *testing.T) {
	ws, rysh, agent := cursorFixture(t)
	if err := os.Remove(filepath.Join(rysh, "sandbox", "shell-rules.json")); err != nil {
		t.Fatal(err)
	}
	var c capturedExec
	var stderr bytes.Buffer
	if runtime.GOOS == "darwin" {
		rc := Main([]string{"--agent", "cursor", "--sandbox", "m", "--rysh-dir", rysh, "--workspace", ws, "--", agent}, cursorEnv, &bytes.Buffer{}, &stderr, c.fn)
		if rc != sandboxExitCode || c.called || !strings.Contains(stderr.String(), "shell rules") {
			t.Errorf("no published shell rules: rc=%d called=%v stderr=%s", rc, c.called, stderr.String())
		}
	}
	stderr.Reset()
	rc := Main([]string{"--agent", "cursor", "--sandbox", "box", "--rysh-dir", rysh, "--workspace", ws, "--", agent}, cursorEnv, &bytes.Buffer{}, &stderr, c.fn)
	if rc != sandboxExitCode || c.called || !strings.Contains(stderr.String(), "macos") {
		t.Errorf("container profile: rc=%d called=%v stderr=%s", rc, c.called, stderr.String())
	}
}
