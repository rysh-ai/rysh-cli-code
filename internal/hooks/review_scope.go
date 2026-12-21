// SPDX-License-Identifier: Apache-2.0

package hooks

// review_scope.go — design 139 r3 (PR-REVIEW a, security-lead-rysh-code 15691
// MED-1a): a PR reviewer pane is plan-first AND may read only inside its PR
// worktree. The PR's author wrote that tree, so a path is judged after every
// symlink in it is resolved, and a path that does not exist is refused.

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
)

// ClaudeSettingsForReview is the plan-first settings of a reviewer pane whose
// reads are held to readRoot (`hook emit --plan-first --read-root <root>`).
func ClaudeSettingsForReview(ryshBin, ryshDir, session, readRoot string) ([]byte, error) {
	if readRoot == "" || !filepath.IsAbs(readRoot) {
		return nil, errors.New("hooks: a reviewer pane needs the absolute path of its worktree")
	}
	return claudeSettings(ryshBin, ryshDir, session, true, readRoot)
}

// readScopeRefusal is the reason claude is handed; it never echoes a path.
func readScopeRefusal(tool string) string {
	if !planFirstToolName.MatchString(tool) {
		tool = "this tool"
	}
	return "rysh review: " + tool + " may read only inside the pull request's worktree"
}

// planFirstReadScope is "" when the hook input's tool reads only inside root
// (symlinks resolved), else the refusal claude is handed. The session's own
// folder (cwd) must be inside root too, and a relative path is read from it,
// as the agent reads it (row 15847 N-2).
func planFirstReadScope(data []byte, root string) string {
	tool, err := planFirstToolOf(data)
	if err != nil {
		return "rysh review: unreadable hook input"
	}
	var in struct {
		ToolInput map[string]json.RawMessage `json:"tool_input"`
		Cwd       json.RawMessage            `json:"cwd"`
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return readScopeRefusal(tool)
	}
	str := func(key string) (string, bool) {
		raw, ok := in.ToolInput[key]
		if !ok {
			return "", true
		}
		var s string
		return s, json.Unmarshal(raw, &s) == nil
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(root) {
		return readScopeRefusal(tool)
	}
	var cwd string
	if json.Unmarshal(in.Cwd, &cwd) != nil || !filepath.IsAbs(cwd) {
		return readScopeRefusal(tool)
	}
	inside := func(p string) bool {
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		real, err := filepath.EvalSymlinks(filepath.Clean(p))
		if err != nil {
			return false
		}
		rel, err := filepath.Rel(realRoot, real)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
	}
	if !inside(cwd) {
		return readScopeRefusal(tool)
	}
	switch tool {
	case "Read":
		p, ok := str("file_path")
		if !ok || p == "" || !inside(p) {
			return readScopeRefusal(tool)
		}
	case "Grep", "Glob":
		p, ok := str("path")
		if !ok || (p != "" && !inside(p)) {
			return readScopeRefusal(tool)
		}
		if tool == "Glob" {
			pat, ok := str("pattern")
			if !ok || filepath.IsAbs(pat) || strings.HasPrefix(pat, "~") || strings.HasPrefix(pat, "/") {
				return readScopeRefusal(tool)
			}
			for _, el := range strings.FieldsFunc(pat, func(r rune) bool { return r == '/' || r == filepath.Separator }) {
				if el == ".." {
					return readScopeRefusal(tool)
				}
			}
		}
	}
	return ""
}
