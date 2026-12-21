// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"bytes"
	"strings"
	"testing"
)

// DESKTOP-FIRST-RUN (founder 2026-12-19): ##claude in a pane whose PATH has no
// claude printed only "exec-clean: claude: not found in PATH" — no word on what
// to do. It now says plainly that claude is not installed or not on this
// pane's PATH, and gives the official install line. Nothing is started.

func runNotFound(t *testing.T, agent, prog string) (rc int, stderr string, execed bool) {
	t.Helper()
	dir := t.TempDir() // an empty PATH dir: nothing is found
	var out, errb bytes.Buffer
	rc = Main([]string{"--agent", agent, "--", prog, "--session-id", "00000000-0000-4000-8000-000000000000"},
		[]string{"PATH=" + dir, "HOME=" + dir}, &out, &errb,
		func(string, []string, []string) error { execed = true; return nil })
	return rc, errb.String(), execed
}

func TestClaudeNotFoundSaysHowToInstall(t *testing.T) {
	rc, stderr, execed := runNotFound(t, "claude", "claude")
	if execed {
		t.Fatal("something was exec'd although claude is not on PATH")
	}
	if rc != 127 {
		t.Fatalf("rc = %d, want 127 (command not found)", rc)
	}
	for _, want := range []string{
		"claude is not installed, or not on this pane's PATH",
		"curl -fsSL https://claude.ai/install.sh | bash",
		"##claude",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stderr, "exec-clean:") {
		t.Errorf("stderr still shows the internal exec-clean line:\n%s", stderr)
	}
}

func TestOtherAgentNotFoundKeepsItsLine(t *testing.T) {
	rc, stderr, execed := runNotFound(t, "codex", "codex")
	if execed || rc != 127 {
		t.Fatalf("rc = %d execed = %v, want 127 and nothing exec'd", rc, execed)
	}
	if !strings.Contains(stderr, "codex: not found in PATH") {
		t.Errorf("stderr = %q, want the not-found line", stderr)
	}
	if strings.Contains(stderr, "claude.ai/install.sh") {
		t.Errorf("codex got the claude install line: %q", stderr)
	}
}
