// SPDX-License-Identifier: Apache-2.0

package promptlib

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// PROMPT-LIB (root design 150): load, version pin, render, search order and
// the path rules.

func realTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func writePrompt(t *testing.T, dir, name, text string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name+".md")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func repoPrompts(root string) string { return filepath.Join(root, ".rysh", "prompts") }

const reviewV2 = "---\nname: review\nversion: 2\nvars: [pr]\n---\nOur review of PR {{pr}}: check the migration first.\n"

func TestRenderFillsVarsAndRefusesMissing(t *testing.T) {
	p, err := Parse("ship", []byte("---\nname: ship\nversion: 1\nvars: [pr, branch]\n---\nMerge PR {{pr}} into {{branch}}.\nThen tag {{branch}}.\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "ship" || p.Version != 1 || strings.Join(p.Vars, ",") != "pr,branch" {
		t.Fatalf("parsed = %+v", p)
	}
	got, err := p.Render(map[string]string{"pr": "12", "branch": "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if got != "Merge PR 12 into dev.\nThen tag dev.\n" {
		t.Errorf("render = %q", got)
	}
	if _, err := p.Render(map[string]string{"pr": "12"}); !errors.Is(err, ErrMissingVar) || !strings.Contains(err.Error(), "branch") {
		t.Errorf("missing branch: err = %v, want ErrMissingVar naming branch", err)
	}
	if _, err := p.Render(map[string]string{"pr": "12", "branch": "dev", "extra": "x"}); !errors.Is(err, ErrUnknownVar) {
		t.Errorf("extra var: err = %v, want ErrUnknownVar", err)
	}
	if got := OneLine("a\n  b\tc\r\nd "); got != "a b c d" {
		t.Errorf("OneLine = %q", got)
	}
}

func TestRenderRefusesControlBytes(t *testing.T) {
	p, err := Parse("x", []byte("---\nname: x\nversion: 1\nvars: [v]\n---\nsay {{v}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"a\nb", "a\rb", "a\x1b[2Jb", "a\x00b", "a\x7fb", "a\tb"} {
		if _, err := p.Render(map[string]string{"v": v}); !errors.Is(err, ErrControl) {
			t.Errorf("value %q: err = %v, want ErrControl", v, err)
		}
	}
	if _, err := p.Render(map[string]string{"v": strings.Repeat("a", MaxRendered)}); !errors.Is(err, ErrTooBig) {
		t.Errorf("huge value: err = %v, want ErrTooBig", err)
	}
	if _, err := p.Render(map[string]string{"v": "ünïcode ok"}); err != nil {
		t.Errorf("plain unicode refused: %v", err)
	}
}

func TestPinnedVersionMismatchRefused(t *testing.T) {
	root := realTemp(t)
	writePrompt(t, repoPrompts(root), "review", reviewV2)
	l := Lib{RepoRoot: root}
	if p, err := l.Get("review@2"); err != nil || p.Version != 2 || p.Source != SourceRepo {
		t.Fatalf("review@2 = %+v, %v", p, err)
	}
	// The built-in review is version 1, but the repo copy wins the search: no
	// fallback to another place's version.
	if _, err := l.Get("review@1"); !errors.Is(err, ErrVersion) {
		t.Errorf("review@1: err = %v, want ErrVersion", err)
	}
	if _, err := l.Get("review@9"); !errors.Is(err, ErrVersion) {
		t.Errorf("review@9: err = %v, want ErrVersion", err)
	}
	for _, ref := range []string{"review@", "review@x", "review@0", "review@-1", "@1"} {
		if _, _, err := ParseRef(ref); err == nil {
			t.Errorf("ParseRef(%q) accepted", ref)
		}
	}
	if n, v, err := ParseRef("fix-failing-test@3"); err != nil || n != "fix-failing-test" || v != 3 {
		t.Errorf("ParseRef = %q %d %v", n, v, err)
	}
	if n, v, err := ParseRef("review"); err != nil || n != "review" || v != 0 {
		t.Errorf("ParseRef(review) = %q %d %v", n, v, err)
	}
}

func TestPromptPathCannotEscapeDir(t *testing.T) {
	outside := realTemp(t)
	secret := writePrompt(t, outside, "leak", "---\nname: leak\nversion: 1\n---\nOUTSIDE TEXT\n")

	// A prompt file that is a link.
	root := realTemp(t)
	writePrompt(t, repoPrompts(root), "ok", "---\nname: ok\nversion: 1\n---\nfine\n")
	if err := os.Symlink(secret, filepath.Join(repoPrompts(root), "leak.md")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	l := Lib{RepoRoot: root}
	if _, err := l.Get("leak"); err == nil {
		t.Error("Get read a prompt through a file link")
	}
	ps, _ := l.List()
	for _, p := range ps {
		if p.Name == "leak" || strings.Contains(p.Body, "OUTSIDE") {
			t.Errorf("List followed a link: %+v", p)
		}
	}

	// .rysh/prompts itself is a link out of the repo.
	root2 := realTemp(t)
	if err := os.MkdirAll(filepath.Join(root2, ".rysh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, repoPrompts(root2)); err != nil {
		t.Fatal(err)
	}
	if _, err := (Lib{RepoRoot: root2}).Get("leak"); err == nil {
		t.Error("Get read through a linked .rysh/prompts")
	}

	// .rysh is a link.
	root3 := realTemp(t)
	inner := realTemp(t)
	writePrompt(t, filepath.Join(inner, "prompts"), "leak", "---\nname: leak\nversion: 1\n---\nOUTSIDE TEXT\n")
	if err := os.Symlink(inner, filepath.Join(root3, ".rysh")); err != nil {
		t.Fatal(err)
	}
	if _, err := (Lib{RepoRoot: root3}).Get("leak"); err == nil {
		t.Error("Get read through a linked .rysh")
	}

	// Names that are paths.
	for _, ref := range []string{"../leak", "a/b", "..", ".hidden", "Upper", "a_b", strings.Repeat("a", 65)} {
		if _, err := l.Get(ref); !errors.Is(err, ErrBadName) {
			t.Errorf("Get(%q): err = %v, want ErrBadName", ref, err)
		}
	}
	if !ValidName("fix-failing-test") || !ValidName(strings.Repeat("a", 64)) {
		t.Error("ValidName refused a good name")
	}

	// A file over the cap.
	writePrompt(t, repoPrompts(root), "big", "---\nname: big\nversion: 1\n---\n"+strings.Repeat("x", MaxFile))
	if _, err := l.Get("big"); !errors.Is(err, ErrTooBig) {
		t.Errorf("big: err = %v, want ErrTooBig", err)
	}
}

func TestRepoPromptBeatsBuiltin(t *testing.T) {
	root := realTemp(t)
	writePrompt(t, repoPrompts(root), "review", reviewV2)
	l := Lib{RepoRoot: root}
	p, err := l.Get("review")
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != SourceRepo || !p.ShadowsBuiltin || !strings.Contains(p.Body, "migration first") {
		t.Errorf("review = %+v, want the repo copy marked as replacing the built-in", p)
	}
	// Without the repo copy the built-in answers.
	b, err := (Lib{}).Get("review")
	if err != nil || b.Source != SourceBuiltin || b.ShadowsBuiltin {
		t.Errorf("built-in review = %+v, %v", b, err)
	}
	ps, errs := l.List()
	if len(errs) != 0 {
		t.Fatalf("List errors: %v", errs)
	}
	n := 0
	for _, q := range ps {
		if q.Name == "review" {
			n++
			if q.Source != SourceRepo {
				t.Errorf("List review source = %s", q.Source)
			}
		}
	}
	if n != 1 {
		t.Errorf("List has review %d times, want once (the winner)", n)
	}
}

func TestTeamDirBetweenRepoAndBuiltin(t *testing.T) {
	root, team := realTemp(t), realTemp(t)
	writePrompt(t, team, "review", "---\nname: review\nversion: 5\n---\nteam review\n")
	writePrompt(t, team, "standup", "---\nname: standup\nversion: 1\n---\nteam standup\n")
	writePrompt(t, repoPrompts(root), "standup", "---\nname: standup\nversion: 3\n---\nrepo standup\n")
	l := Lib{RepoRoot: root, TeamDir: team}
	if p, err := l.Get("standup"); err != nil || p.Source != SourceRepo || p.Version != 3 {
		t.Errorf("standup = %+v, %v; want the repo copy", p, err)
	}
	if p, err := l.Get("review"); err != nil || p.Source != SourceTeam || !p.ShadowsBuiltin {
		t.Errorf("review = %+v, %v; want the team copy", p, err)
	}
	// The team dir may itself be a link (the user's own home), files in it may not.
	link := filepath.Join(realTemp(t), "prompts")
	if err := os.Symlink(team, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if p, err := (Lib{TeamDir: link}).Get("standup"); err != nil || p.Source != SourceTeam {
		t.Errorf("linked team dir: %+v, %v", p, err)
	}
}

func TestHeaderNameMustMatchFile(t *testing.T) {
	for _, tc := range []struct{ file, text string }{
		{"a", "---\nname: b\nversion: 1\n---\nx\n"},
		{"a", "---\nversion: 1\n---\nx\n"},
		{"a", "---\nname: a\n---\nx\n"},
		{"a", "---\nname: a\nversion: 0\n---\nx\n"},
		{"a", "---\nname: a\nversion: one\n---\nx\n"},
		{"a", "no header at all\n"},
		{"a", "---\nname: a\nversion: 1\nx\n"},
		{"a", "---\nname: a\nversion: 1\nvars: [Bad-Var]\n---\n{{Bad-Var}}\n"},
		{"a", "---\nname: a\nversion: 1\n---\n   \n"},
	} {
		if _, err := Parse(tc.file, []byte(tc.text)); !errors.Is(err, ErrBadFile) {
			t.Errorf("Parse(%q, %q): err = %v, want ErrBadFile", tc.file, tc.text, err)
		}
	}
	p, err := Parse("a", []byte("---\nname: a\nversion: 1\nagent: codex\n---\nbody\n"))
	if err != nil || p.Agent != "codex" || p.Body != "body\n" {
		t.Errorf("Parse = %+v, %v", p, err)
	}
}

func TestUndeclaredPlaceholderIsLoadError(t *testing.T) {
	if _, err := Parse("a", []byte("---\nname: a\nversion: 1\nvars: [pr]\n---\nPR {{pr}} on {{brnch}}\n")); !errors.Is(err, ErrBadFile) || !strings.Contains(err.Error(), "brnch") {
		t.Errorf("err = %v, want ErrBadFile naming brnch", err)
	}
	// Single braces are left alone (code in a prompt).
	p, err := Parse("a", []byte("---\nname: a\nversion: 1\n---\nfunc f() { return }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := p.Render(nil); err != nil || got != "func f() { return }\n" {
		t.Errorf("render = %q, %v", got, err)
	}
}

func TestBuiltinStartersLoad(t *testing.T) {
	ps, errs := (Lib{}).List()
	if len(errs) != 0 {
		t.Fatalf("built-in errors: %v", errs)
	}
	want := map[string]bool{"review": true, "fix-failing-test": true, "write-changelog": true}
	for _, p := range ps {
		if p.Source != SourceBuiltin || p.Version < 1 || p.Body == "" {
			t.Errorf("built-in %+v", p)
		}
		delete(want, p.Name)
	}
	if len(want) != 0 {
		t.Errorf("missing built-ins: %v", want)
	}
	r, err := (Lib{}).Get("review@1")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := r.Render(map[string]string{"pr": "12"}); err != nil || !strings.Contains(got, "12") {
		t.Errorf("review@1 pr=12 = %q, %v", got, err)
	}
}
