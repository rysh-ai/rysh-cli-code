// SPDX-License-Identifier: Apache-2.0

package importer

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/script"
)

// fakeSessionStub is a stand-in for the rysh binary that answers the ## lines
// an import script sends the way a session does, and logs each one. A fresh
// session (FRESH=1) has one tab, "tab-1", with one idle pane; otherwise the
// session already has two tabs.
const fakeSessionStub = `#!/bin/bash
cmd=""
while [ $# -gt 0 ]; do
  case "$1" in
    --) shift; cmd="$*"; break ;;
    *) shift ;;
  esac
done
cmd="${cmd#"##"}"
printf '%s\n' "$cmd" >> "$LOG"
case "$cmd" in
  "tab list")
    if [ "$FRESH" = 1 ] && [ ! -e "$STATE/newtab" ]; then
      printf '> [1] tab-1                 id=tab-fresh  panes=1\n'
    else
      printf '> [1] tab-1                 id=tab-fresh  panes=3\n'
      printf '  [2] other                 id=tab-other  panes=1\n'
      [ -e "$STATE/newtab" ] && printf '  [3] tab-3                 id=tab-new  panes=1\n'
    fi ;;
  "new tab") : > "$STATE/newtab" ;;
  "pane list --tab tab-fresh --json")
    printf '{"panes":[{"id":"p0","title":"t","tab_id":"tab-fresh","lane_id":"l","stack_id":"s","status":"idle","mode":"shell","needs_you":false,"active":true}]}\n' ;;
  "pane list --tab "*)
    printf '[rysh] panes in tab "x"  id=%s  (2 lanes, %s panes)\n' "${cmd##* }" "$PANES"
    i=1; while [ "$i" -le "$PANES" ]; do printf '      [1] name-%s   id=pane-%s\n' "$i" "$i"; i=$((i+1)); done ;;
esac
exit 0
`

// runImportScript runs src the way `rysh script` does, against the stub.
func runImportScript(t *testing.T, src string, fresh bool, panes int) []string {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "rysh-stub")
	if err := os.WriteFile(stub, []byte(fakeSessionStub), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := script.Transpile(src)
	if err != nil {
		t.Fatalf("transpile: %v", err)
	}
	body := filepath.Join(dir, "import.rysh")
	prelude := filepath.Join(dir, "prelude.sh")
	if err := os.WriteFile(body, []byte(res.Bash), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prelude, []byte(script.Prelude(body)), 0o600); err != nil {
		t.Fatal(err)
	}
	logf := filepath.Join(dir, "log")
	f := "0"
	if fresh {
		f = "1"
	}
	cmd := exec.Command("bash", prelude)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "RYSH_BIN=" + stub, "RYSH_SESSION=s",
		"LOG=" + logf, "STATE=" + dir, "FRESH=" + f, "PANES=" + strconv.Itoa(panes)}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	data, err := os.ReadFile(logf)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func conductorTwoLanePlan(t *testing.T) *Plan {
	t.Helper()
	in := ConductorInput{Root: conductorRoot, Worktrees: porcelainFor(
		fixtureHome+"/conductor/workspaces/shop/paris",
		fixtureHome+"/conductor/workspaces/shop/tokyo",
	), Settings: []byte("[scripts.run.web]\ncommand = \"npm run dev\"\n")}
	p, err := ParseConductor(in, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The panes get the names the preview showed, folded to a rysh name word.
// Before, the names were only comments in the script and every pane came up
// as a random "massive-dragon", so nobody could tell the workspaces apart.
func TestScriptNamesPanes(t *testing.T) {
	log := runImportScript(t, Script(conductorTwoLanePlan(t)), false, 4)
	want := []string{
		"pane name pane-1 paris-b0", "pane name pane-2 paris-run-web",
		"pane name pane-3 tokyo-b1", "pane name pane-4 tokyo-run-web",
	}
	joined := strings.Join(log, "\n")
	for _, w := range want {
		if !strings.Contains(joined, w) {
			t.Errorf("no %q in\n%s", w, joined)
		}
	}
}

// A session created for the import opens with an empty tab-1; the layout
// goes there instead of leaving a blank tab in front of it.
func TestScriptReusesTheFreshTab(t *testing.T) {
	log := runImportScript(t, Script(conductorTwoLanePlan(t)), true, 4)
	joined := strings.Join(log, "\n")
	if strings.Contains(joined, "new tab") {
		t.Errorf("a fresh session must not get a second tab:\n%s", joined)
	}
	if !strings.Contains(joined, "tab name tab-fresh conductor shop") {
		t.Errorf("the fresh tab must be renamed:\n%s", joined)
	}
	// A session with tabs of its own gets a new tab, as before.
	log = runImportScript(t, Script(conductorTwoLanePlan(t)), false, 4)
	joined = strings.Join(log, "\n")
	if !strings.Contains(joined, "new tab") || !strings.Contains(joined, "tab name tab-new conductor shop") {
		t.Errorf("a used session must get a new tab:\n%s", joined)
	}
}

func TestPaneWord(t *testing.T) {
	for in, want := range map[string]string{
		"tokyo (agent/tokyo)":  "tokyo-agent-tokyo",
		"tokyo run web":        "tokyo-run-web",
		"  it's a $test!  ":    "it-s-a-test",
		"warsaw-v2 (detached)": "warsaw-v2-detached",
		"日本":                   "",
	} {
		if got := paneWord(in); got != want {
			t.Errorf("paneWord(%q) = %q, want %q", in, got, want)
		}
	}
}
