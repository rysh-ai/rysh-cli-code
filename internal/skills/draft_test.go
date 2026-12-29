// SPDX-License-Identifier: Apache-2.0

package skills

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SKILLS-CMD a (design 148, security-lead 16157 C-3/C-4): a draft never
// carries a secret, is written only under the project's .claude/skills, never
// over an existing dir, never through a link, never with an exec bit.

// marker builds a credential-shaped value at run time, so no such literal sits
// in the source.
func marker(prefix string) string {
	return prefix + strings.Repeat("Q7x", 6) + "Zk9" + time.Now().UTC().Format("150405")
}

func draftIn(turns ...string) DraftInput {
	return DraftInput{Name: "demo", FromPane: "1.4", SourceKind: "claude", Turns: turns,
		Now: time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)}
}

func readDraft(t *testing.T, dir string) (string, DraftMarker) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	mb, err := os.ReadFile(filepath.Join(dir, DraftMarkerName))
	if err != nil {
		t.Fatal(err)
	}
	var m DraftMarker
	if err := json.Unmarshal(mb, &m); err != nil {
		t.Fatal(err)
	}
	return string(b), m
}

func TestDraftRedactsKnownSecretAndSecretNAT(t *testing.T) {
	proj := realTemp(t)
	known := marker("kn0wn")
	in := draftIn("run the tests in ./internal/skills", "deploy with token "+known+" please", "now tag it")
	in.Known = []string{known}
	in.Redact = func(s string) string { return strings.ReplaceAll(s, known, "[secret]") }
	in.Commands = []string{"go test ./internal/skills", "curl -H 'x: " + known + "' https://example.invalid"}
	res, err := WriteDraft(proj, in)
	if err != nil {
		t.Fatal(err)
	}
	body, m := readDraft(t, res.Dir)
	if strings.Contains(body, known) {
		t.Fatalf("draft carries the known secret")
	}
	if !strings.Contains(body, "run the tests in ./internal/skills") || !strings.Contains(body, "now tag it") {
		t.Errorf("draft lost the plain turns:\n%s", body)
	}
	if m.Withheld < 2 || res.Withheld != m.Withheld {
		t.Errorf("withheld = %d (result %d), want >= 2 (the turn and the command)", m.Withheld, res.Withheld)
	}
	if !strings.HasPrefix(body, "---\nname: demo\n") || !strings.Contains(body, "\ndisable-model-invocation: true\n") {
		t.Errorf("front matter:\n%s", body)
	}
}

func TestDraftWithholdsPrivateKeyBlock(t *testing.T) {
	proj := realTemp(t)
	inner := marker("MIIE")
	block := "-----BEGIN " + "RSA PRIVATE KEY-----\n" + inner + "\n" + inner + "\n-----END " + "RSA PRIVATE KEY-----"
	res, err := WriteDraft(proj, draftIn("use this key:\n"+block+"\nthen push"))
	if err != nil {
		t.Fatal(err)
	}
	body, m := readDraft(t, res.Dir)
	if strings.Contains(body, inner) || strings.Contains(body, "PRIVATE KEY") {
		t.Fatalf("draft carries the key block:\n%s", body)
	}
	if !strings.Contains(body, "then push") || m.Withheld < 4 {
		t.Errorf("withheld = %d, want the whole block (4 lines); body:\n%s", m.Withheld, body)
	}
}

// 16157 C-3: shell history credential lines are withheld.
func TestDraftWithholdsCredentialAssignmentAndAuthHeader(t *testing.T) {
	proj := realTemp(t)
	v1, v2, v3, v4 := marker("a"), marker("b"), marker("c"), marker("d")
	in := draftIn("ship it")
	in.SourceKind = "history"
	in.Commands = []string{
		"export SERVICE_TOKEN=" + v1,
		"export DB_PASSWORD='" + v2 + "'",
		"curl -H 'Authorization: Bearer " + v3 + "' https://api.example.invalid/x",
		"git clone https://bob:" + v4 + "@git.example.invalid/r.git",
		"make test",
	}
	res, err := WriteDraft(proj, in)
	if err != nil {
		t.Fatal(err)
	}
	body, m := readDraft(t, res.Dir)
	for _, v := range []string{v1, v2, v3, v4} {
		if strings.Contains(body, v) {
			t.Fatalf("draft carries a credential value:\n%s", body)
		}
	}
	if !strings.Contains(body, "make test") || m.Withheld != 4 {
		t.Errorf("withheld = %d, want 4; body:\n%s", m.Withheld, body)
	}
}

func TestDraftRefusesOverwrite(t *testing.T) {
	proj := realTemp(t)
	d := filepath.Join(proj, ".claude", "skills", "demo")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteDraft(proj, draftIn("x")); err == nil {
		t.Fatal("WriteDraft over an existing dir: want an error")
	}
	if b, _ := os.ReadFile(filepath.Join(d, "SKILL.md")); string(b) != "mine" {
		t.Errorf("existing SKILL.md changed: %q", b)
	}
	if _, err := os.Lstat(filepath.Join(d, DraftMarkerName)); err == nil {
		t.Error("a marker was added to the existing dir")
	}
	in := draftIn("x")
	in.Name = "../escape"
	if _, err := WriteDraft(proj, in); err == nil {
		t.Error("WriteDraft with a bad name: want an error")
	}
}

func TestDraftProjectScopeOnlyNoExecBit(t *testing.T) {
	proj := realTemp(t)
	res, err := WriteDraft(proj, draftIn("x"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Dir != filepath.Join(proj, ".claude", "skills", "demo") {
		t.Fatalf("draft dir = %q", res.Dir)
	}
	_ = filepath.WalkDir(res.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		info, _ := os.Lstat(p)
		if !d.IsDir() && info.Mode().Perm() != 0o644 {
			t.Errorf("%s mode %v, want 0644", p, info.Mode().Perm())
		}
		return nil
	})
	if _, err := WriteDraft("relative/dir", draftIn("x")); err == nil {
		t.Error("WriteDraft into a relative cwd: want an error")
	}
}

// 16157 C-4: no-follow on every path part; .claude may be a link.
func TestDraftRefusesSymlinkedClaudeDir(t *testing.T) {
	proj, outside := realTemp(t), realTemp(t)
	if err := os.Symlink(outside, filepath.Join(proj, ".claude")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if _, err := WriteDraft(proj, draftIn("x")); err == nil {
		t.Fatal("WriteDraft through a linked .claude: want an error")
	}
	if es, _ := os.ReadDir(outside); len(es) != 0 {
		t.Errorf("wrote through the link: %v", es)
	}
	proj2, outside2 := realTemp(t), realTemp(t)
	if err := os.Mkdir(filepath.Join(proj2, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside2, filepath.Join(proj2, ".claude", "skills")); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteDraft(proj2, draftIn("x")); err == nil {
		t.Fatal("WriteDraft through a linked skills dir: want an error")
	}
	if es, _ := os.ReadDir(outside2); len(es) != 0 {
		t.Errorf("wrote through the link: %v", es)
	}
}

func TestDraftMarkerHoldsCountsOnly(t *testing.T) {
	proj := realTemp(t)
	known := marker("kk")
	in := draftIn("a "+known, "b")
	in.Known = []string{known}
	res, err := WriteDraft(proj, in)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(res.Dir, DraftMarkerName))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for k := range m {
		keys = append(keys, k)
	}
	want := map[string]bool{"made_by": true, "from_pane": true, "source_kind": true, "turns": true, "made_at": true, "redacted": true, "withheld": true}
	for _, k := range keys {
		if !want[k] {
			t.Errorf("marker key %q is not a count or a label", k)
		}
	}
	if len(keys) != len(want) || strings.Contains(string(raw), known) || strings.Contains(string(raw), "\"a ") {
		t.Errorf("marker = %s", raw)
	}
	if m["made_at"] != "2026-12-08T06:00:00Z" || m["made_by"] != "##skills new" || m["turns"] != float64(2) {
		t.Errorf("marker = %s", raw)
	}
}
