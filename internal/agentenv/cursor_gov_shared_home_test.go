// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"bytes"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// CURSOR-GOV (design 137): claude and codex in the same macOS profile share the
// sandbox home with a governed Cursor pane, so they cannot change its hook or
// the rules snapshot it reads either.
func TestMainSandboxSharedHomeKeepsCursorHookReadOnly(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("uses the real macOS backend's Prepare (nothing is executed)")
	}
	for _, kind := range []string{"claude", "codex"} {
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
		if allowHome < 0 {
			t.Fatalf("%s: no home allow in the profile:\n%s", kind, prof)
		}
		for _, p := range []string{filepath.Join(home, ".rysh-gate"), filepath.Join(home, ".cursor", "hooks.json"), filepath.Join(home, ".cursor")} {
			i := strings.LastIndex(prof, `"`+p+`")`)
			line := ""
			if i >= 0 {
				line = prof[strings.LastIndex(prof[:i], "\n")+1 : i]
			}
			if i < allowHome || !strings.HasPrefix(line, "(deny file-write*") {
				t.Errorf("%s: %s is not write-denied after the home allow:\n%s", kind, p, prof)
			}
		}
	}
}
