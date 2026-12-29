// SPDX-License-Identifier: Apache-2.0

package skills

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// SKILLS-CMD a (design 148): Scan reads the agents' skills dirs and the claude
// panes' project dirs, read only, and never follows a link out of a base.

func writeSkillDir(t *testing.T, dir, name, front string, extra map[string]string) string {
	t.Helper()
	d := filepath.Join(dir, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(front+"\n# body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for f, body := range extra {
		if err := os.WriteFile(filepath.Join(d, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func byKey(es []Entry) map[string]Entry {
	m := map[string]Entry{}
	for _, e := range es {
		m[e.Agent+"/"+e.Source+"/"+e.Name] = e
	}
	return m
}

func TestScanSourcesBundledUserProject(t *testing.T) {
	h, ts := homeDirs(t)
	claudeDir := filepath.Join(h, ".claude", "skills")
	codexDir := filepath.Join(h, ".codex", "skills")
	writeSkillDir(t, claudeDir, "rysh", "---\nname: rysh\ndescription: drive rysh\n---", map[string]string{MarkerName: `{"managed_by":"rysh","skill":"rysh","skills_commit":"` + oldCommit + `","files":{"SKILL.md":"x"}}`})
	writeSkillDir(t, claudeDir, "my-notes", "---\nname: my-notes\ndescription: notes\n---", nil)
	writeSkillDir(t, codexDir, "codex-only", "---\nname: codex-only\ndescription: c\n---", nil)
	proj := realTemp(t)
	writeSkillDir(t, filepath.Join(proj, ".claude", "skills"), "pr-writer", "---\nname: pr-writer\ndescription: Write a PR description.\n---", nil)
	writeSkillDir(t, filepath.Join(proj, ".claude", "skills"), "demo", "---\nname: demo\ndescription: d\n---", map[string]string{DraftMarkerName: `{"made_by":"##skills new"}`})

	got := byKey(Scan(ScanInput{Targets: ts, Panes: []PaneInfo{
		{ID: "1.2", Kind: "claude", Cwd: h},
		{ID: "1.4", Kind: "claude", Cwd: proj},
		{ID: "1.7", Kind: "codex", Cwd: proj},
		{ID: "1.9", Kind: "opencode", Cwd: proj},
	}}))
	want := map[string][]string{
		"claude/bundled/rysh":      {"1.2", "1.4"},
		"claude/user/my-notes":     {"1.2", "1.4"},
		"codex/user/codex-only":    {"1.7"},
		"claude/project/pr-writer": {"1.4"},
		"claude/draft/demo":        {"1.4"},
	}
	if len(got) != len(want) {
		t.Fatalf("Scan = %v, want keys %v", got, want)
	}
	for k, panes := range want {
		e, ok := got[k]
		if !ok {
			t.Fatalf("missing %s in %v", k, got)
		}
		if !reflect.DeepEqual(e.Panes, panes) {
			t.Errorf("%s panes = %v, want %v", k, e.Panes, panes)
		}
	}
	if p := got["claude/project/pr-writer"].Path; p != filepath.Join(proj, ".claude", "skills", "pr-writer") {
		t.Errorf("project path = %q", p)
	}
}

func TestScanRefusesSymlinkOutOfBase(t *testing.T) {
	h, ts := homeDirs(t)
	claudeDir := filepath.Join(h, ".claude", "skills")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := realTemp(t)
	writeSkillDir(t, outside, "leak", "---\nname: leak\ndescription: outside\n---", nil)
	if err := os.Symlink(filepath.Join(outside, "leak"), filepath.Join(claudeDir, "leak")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	// A project whose .claude is a link out of the cwd.
	proj := realTemp(t)
	if err := os.Symlink(filepath.Join(outside), filepath.Join(proj, ".claude")); err != nil {
		t.Fatal(err)
	}
	writeSkillDir(t, filepath.Join(outside, "skills"), "via-link", "---\nname: via-link\ndescription: x\n---", nil)
	// A SKILL.md that is itself a link.
	ok := writeSkillDir(t, claudeDir, "ok", "---\nname: ok\ndescription: fine\n---", nil)
	lk := filepath.Join(claudeDir, "lnk")
	if err := os.MkdirAll(lk, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ok, "SKILL.md"), filepath.Join(lk, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	got := byKey(Scan(ScanInput{Targets: ts, Panes: []PaneInfo{{ID: "1.1", Kind: "claude", Cwd: proj}}}))
	for k := range got {
		if strings.Contains(k, "leak") || strings.Contains(k, "via-link") {
			t.Errorf("Scan followed a link: %s", k)
		}
	}
	if e, ok := got["claude/user/lnk"]; ok && e.Description != "" {
		t.Errorf("Scan read a SKILL.md through a link: %+v", e)
	}
	if _, ok := got["claude/user/ok"]; !ok {
		t.Errorf("Scan lost the plain skill: %v", got)
	}
}

func TestScanReadsFrontMatterNameAndDescription(t *testing.T) {
	h, ts := homeDirs(t)
	claudeDir := filepath.Join(h, ".claude", "skills")
	writeSkillDir(t, claudeDir, "quoted", "---\nname: quoted\ndescription: \"Write release notes: from the diff\"\nallowed-tools: Bash\n---", nil)
	writeSkillDir(t, claudeDir, "nofront", "# no front matter", nil)
	got := byKey(Scan(ScanInput{Targets: ts, Panes: []PaneInfo{{ID: "1.1", Kind: "claude", Cwd: h}}}))
	if d := got["claude/user/quoted"].Description; d != "Write release notes: from the diff" {
		t.Errorf("description = %q", d)
	}
	if e, ok := got["claude/user/nofront"]; !ok || e.Description != "" {
		t.Errorf("nofront = %+v (%v): want listed with no description", e, ok)
	}
}

func TestScanSkipsBadNames(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"rysh", true}, {"pr-writer", true}, {"a1", true}, {strings.Repeat("a", 64), true},
		{"", false}, {"-x", false}, {"Upper", false}, {"a_b", false}, {"a.b", false}, {"..", false},
		{"a/b", false}, {strings.Repeat("a", 65), false}, {".hidden", false},
	} {
		if got := ValidName(tc.name); got != tc.ok {
			t.Errorf("ValidName(%q) = %v, want %v", tc.name, got, tc.ok)
		}
	}
	h, ts := homeDirs(t)
	claudeDir := filepath.Join(h, ".claude", "skills")
	writeSkillDir(t, claudeDir, "Bad_Name", "---\nname: x\n---", nil)
	writeSkillDir(t, claudeDir, "good", "---\nname: good\n---", nil)
	got := byKey(Scan(ScanInput{Targets: ts, Panes: []PaneInfo{{ID: "1.1", Kind: "claude", Cwd: h}}}))
	if _, bad := got["claude/user/Bad_Name"]; bad || len(got) != 1 {
		t.Errorf("Scan = %v, want only good", got)
	}
}

// 16157 C-5: agent.cwd is used only if absolute and already Clean.
func TestScanIgnoresRelativeOrUncleanCwd(t *testing.T) {
	_, ts := homeDirs(t)
	proj := realTemp(t)
	writeSkillDir(t, filepath.Join(proj, ".claude", "skills"), "pr-writer", "---\nname: pr-writer\n---", nil)
	rel, err := filepath.Rel(mustGetwd(t), proj)
	if err != nil {
		t.Fatal(err)
	}
	got := byKey(Scan(ScanInput{Targets: ts, Panes: []PaneInfo{
		{ID: "1.1", Kind: "claude", Cwd: rel},
		{ID: "1.2", Kind: "claude", Cwd: proj + "/sub/.."},
		{ID: "1.3", Kind: "claude", Cwd: proj + "/"},
		{ID: "1.4", Kind: "claude", Cwd: proj},
	}}))
	// Only the clean absolute cwd sees it (the control: a nil Scan fails here).
	if e := got["claude/project/pr-writer"]; !reflect.DeepEqual(e.Panes, []string{"1.4"}) {
		t.Errorf("project skill panes = %v, want only the clean absolute cwd [1.4]", e.Panes)
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	d, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return d
}
