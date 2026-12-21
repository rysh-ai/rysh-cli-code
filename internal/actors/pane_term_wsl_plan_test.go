// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
)

// WSL-PANES: a wsl pane shell gets the pane's own variables (identity, proxy base URLs, TERM) forwarded into
// WSL through WSLENV, since a WSL process sees only the Windows variables WSLENV names.
func TestPlanWindowsShellWSL(t *testing.T) {
	base := []string{`Path=C:\w`, "WSLENV=GOPATH/p", "RYSH_WEB_PORT=7"}
	extras := []string{"TERM=xterm-256color", "RYSH_PANE_ID=p1", "ANTHROPIC_BASE_URL=http://127.0.0.1:9/p1", `PWD=C:\work`}
	look := func(name string) (string, error) { return `C:\Windows\System32\` + name, nil }
	noEnv := func(string) string { return "" }

	argv, env, err := planWindowsShell("wsl:rysh-wsl1", true, base, extras, noEnv, look)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(argv, " ") != `C:\Windows\System32\wsl.exe -d rysh-wsl1` {
		t.Errorf("argv = %q, want wsl.exe -d rysh-wsl1 and no prompt hook", argv)
	}
	joined := "\n" + strings.Join(env, "\n") + "\n"
	want := "\nWSLENV=GOPATH/p:TERM/u:RYSH_PANE_ID/u:ANTHROPIC_BASE_URL/u\n"
	if !strings.Contains(joined, want) {
		t.Errorf("env lacks %q (PWD stays out: a Windows path is no Linux cwd):\n%s", strings.TrimSpace(want), joined)
	}
	if strings.Contains(joined, "\nRYSH_WEB_PORT=") {
		t.Errorf("env still has RYSH_WEB_PORT:\n%s", joined)
	}

	// Any other shell leaves WSLENV alone.
	_, env, err = planWindowsShell("cmd", true, base, extras, noEnv, look)
	if err != nil {
		t.Fatal(err)
	}
	if j := strings.Join(env, "\n"); !strings.Contains(j, "WSLENV=GOPATH/p\n") && !strings.HasSuffix(j, "WSLENV=GOPATH/p") {
		t.Errorf("cmd pane changed WSLENV:\n%s", j)
	}
}
