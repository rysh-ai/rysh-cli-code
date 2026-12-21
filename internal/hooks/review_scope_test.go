// SPDX-License-Identifier: Apache-2.0

package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// Design 139 r3 MED-1a: a reviewer's Read, Glob and Grep stay inside the PR
// worktree; a path that leaves it, by .., by an absolute path or through a
// symlink the PR added, is refused before claude runs the tool.
func TestPlanFirstReadScopeHoldsReadsToTheWorktree(t *testing.T) {
	root := filepath.Join(t.TempDir(), "wt") // t.TempDir is itself under a symlink on macOS
	outside := filepath.Join(t.TempDir(), "secret.txt")
	for _, p := range []string{filepath.Join(root, "a.go"), outside} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(root, "dirlink")); err != nil {
		t.Fatal(err)
	}
	in := func(tool string, input map[string]any) []byte {
		b, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": tool, "tool_input": input, "cwd": root})
		return b
	}
	home, _ := os.UserHomeDir()
	for name, c := range map[string]struct {
		data []byte
		ok   bool
	}{
		"read inside":         {in("Read", map[string]any{"file_path": filepath.Join(root, "a.go")}), true},
		"read relative":       {in("Read", map[string]any{"file_path": "a.go"}), true},
		"grep no path":        {in("Grep", map[string]any{"pattern": "x"}), true},
		"grep inside":         {in("Grep", map[string]any{"pattern": "x", "path": filepath.Join(root, "sub")}), true},
		"glob relative":       {in("Glob", map[string]any{"pattern": "**/*.go"}), true},
		"task list":           {in("TaskList", map[string]any{}), true},
		"read outside":        {in("Read", map[string]any{"file_path": outside}), false},
		"read dotdot":         {in("Read", map[string]any{"file_path": filepath.Join(root, "..", "x")}), false},
		"read home":           {in("Read", map[string]any{"file_path": filepath.Join(home, ".ssh", "id_ed25519")}), false},
		"read symlink":        {in("Read", map[string]any{"file_path": filepath.Join(root, "link")}), false},
		"read via dir link":   {in("Read", map[string]any{"file_path": filepath.Join(root, "dirlink", "secret.txt")}), false},
		"grep outside":        {in("Grep", map[string]any{"pattern": "x", "path": filepath.Dir(outside)}), false},
		"grep dir link":       {in("Grep", map[string]any{"pattern": "x", "path": filepath.Join(root, "dirlink")}), false},
		"glob absolute":       {in("Glob", map[string]any{"pattern": "/etc/*"}), false},
		"glob dotdot":         {in("Glob", map[string]any{"pattern": "../**"}), false},
		"glob path outside":   {in("Glob", map[string]any{"pattern": "*", "path": home}), false},
		"read missing inside": {in("Read", map[string]any{"file_path": filepath.Join(root, "nope", "x")}), false},
		"not json":            {[]byte("{"), false},
	} {
		why := planFirstReadScope(c.data, root)
		if c.ok && why != "" {
			t.Errorf("%s: refused: %s", name, why)
		}
		if !c.ok && why == "" {
			t.Errorf("%s: allowed", name)
		}
		if why != "" && (strings.Contains(why, outside) || strings.Contains(why, home)) {
			t.Errorf("%s: the refusal echoes the path: %s", name, why)
		}
	}
}

func TestReviewSettingsCarryTheReadRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "wt it's")
	raw, err := ClaudeSettingsForReview(wintest.AbsPath("/bin/rysh"), "/w/.rysh", "s", root)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	want, _ := json.Marshal(" --plan-first --read-root " + shellQuote(root) + " || exit 2") // as the JSON text holds it
	if !strings.Contains(s, strings.Trim(string(want), `"`)) {
		t.Fatalf("PreToolUse gate lacks the read root:\n%s", s)
	}
	if !strings.Contains(s, `"disableAllHooks": false`) {
		t.Errorf("review settings can be switched off:\n%s", s)
	}
	for _, bad := range []string{"", "relative/wt"} {
		if _, err := ClaudeSettingsForReview(wintest.AbsPath("/bin/rysh"), "/w/.rysh", "s", bad); err == nil {
			t.Errorf("read root %q accepted", bad)
		}
	}
	if _, err := ClaudeSettingsForReview("rysh", "/w/.rysh", "s", root); err == nil {
		t.Error("rysh from PATH accepted")
	}
}

// N-2 (row 15847): the session's own folder must be inside the root, and a
// relative path is read from it, as the agent reads it.
func TestPlanFirstReadScopeNeedsCwdInsideTheRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "wt")
	outside := t.TempDir()
	for _, d := range []string{filepath.Join(root, "sub"), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{filepath.Join(root, "a.go"), filepath.Join(root, "sub", "b.go"), filepath.Join(outside, "a.go")} {
		if err := os.WriteFile(p, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "out")); err != nil {
		t.Fatal(err)
	}
	in := func(cwd any, tool string, input map[string]any) []byte {
		m := map[string]any{"hook_event_name": "PreToolUse", "tool_name": tool, "tool_input": input}
		if cwd != nil {
			m["cwd"] = cwd
		}
		b, _ := json.Marshal(m)
		return b
	}
	sub := filepath.Join(root, "sub")
	for name, c := range map[string]struct {
		data []byte
		ok   bool
	}{
		"cwd root":            {in(root, "Read", map[string]any{"file_path": "a.go"}), true},
		"cwd sub, relative":   {in(sub, "Read", map[string]any{"file_path": "b.go"}), true},
		"cwd sub, up to root": {in(sub, "Read", map[string]any{"file_path": "../a.go"}), true},
		"cwd sub, up and out": {in(sub, "Read", map[string]any{"file_path": "../../x"}), false},
		"cwd outside":         {in(outside, "Read", map[string]any{"file_path": "a.go"}), false},
		"cwd outside, grep":   {in(outside, "Grep", map[string]any{"pattern": "x"}), false},
		"cwd outside, glob":   {in(outside, "Glob", map[string]any{"pattern": "*"}), false},
		"cwd outside, abs in": {in(outside, "Read", map[string]any{"file_path": filepath.Join(root, "a.go")}), false},
		"cwd through a link":  {in(filepath.Join(root, "out"), "Grep", map[string]any{"pattern": "x"}), false},
		"cwd relative":        {in("sub", "Read", map[string]any{"file_path": "b.go"}), false},
		"cwd missing":         {in(nil, "Read", map[string]any{"file_path": "a.go"}), false},
		"cwd not a string":    {in(7, "Read", map[string]any{"file_path": "a.go"}), false},
	} {
		why := planFirstReadScope(c.data, root)
		if c.ok && why != "" {
			t.Errorf("%s: refused: %s", name, why)
		}
		if !c.ok && why == "" {
			t.Errorf("%s: allowed", name)
		}
		if why != "" && strings.Contains(why, outside) {
			t.Errorf("%s: the refusal echoes the path: %s", name, why)
		}
	}
}
