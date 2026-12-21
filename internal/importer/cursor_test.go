// SPDX-License-Identifier: Apache-2.0

package importer

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// IMPORT-PACK (sprint 0.2.26, design 065 §cursor). RED first: written before
// cursor.go. testdata/cursor is a project with Cursor's project rules
// (.cursor/rules/*.mdc), the legacy .cursorrules and .cursor/mcp.json.

func cursorInput(t *testing.T, agents []byte) CursorInput {
	t.Helper()
	dir := filepath.Join("testdata", "cursor")
	mdc, err := filepath.Glob(filepath.Join(dir, ".cursor", "rules", "*.mdc"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(mdc)
	var in CursorInput
	for _, f := range append(mdc, filepath.Join(dir, ".cursorrules")) {
		rel, _ := filepath.Rel(dir, f)
		// Labels are slash paths, as `rysh import cursor` builds them
		// (import_cmd.go ToSlash); filepath.Rel gives backslashes on Windows.
		in.Rules = append(in.Rules, NamedFile{Label: filepath.ToSlash(rel), Data: readFixture(t, filepath.Join("cursor", rel))})
	}
	in.MCP = readFixture(t, filepath.Join("cursor", ".cursor", "mcp.json"))
	in.MCPLabel = ".cursor/mcp.json"
	in.MCPExisting = []byte("[\n  {\"name\": \"mine\", \"transport\": \"stdio\", \"command\": \"x\"}\n]\n")
	in.AgentsMD = agents
	return in
}

func change(t *testing.T, p *Plan, path string) string {
	t.Helper()
	for _, c := range p.Changes("") {
		if c.Path == path {
			return string(c.Data)
		}
	}
	t.Fatalf("no change for %s in %v", path, p.changePaths())
	return ""
}

func TestCursorRulesAppendAGENTSWithMarkers(t *testing.T) {
	orig := "# Project\n\nOur own rules stay.\n"
	p, err := ParseCursor(cursorInput(t, []byte(orig)))
	if err != nil {
		t.Fatal(err)
	}
	got := change(t, p, "AGENTS.md")
	if !strings.HasPrefix(got, orig) {
		t.Fatalf("AGENTS.md must keep its text first, byte for byte:\n%s", got)
	}
	if strings.Count(got, CursorBegin) != 1 || strings.Count(got, CursorEnd) != 1 {
		t.Fatalf("want one marked section:\n%s", got)
	}
	for _, want := range []string{"Use gofmt.", "Keep answers short.", "Prefer small diffs.",
		"`**/*.go`", ".cursor/rules/go-style.mdc", ".cursorrules"} {
		if !strings.Contains(got, want) {
			t.Errorf("section lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "alwaysApply:") {
		t.Errorf("front matter copied raw:\n%s", got)
	}

	// A second import replaces only the marked section; text after it stays.
	again, err := ParseCursor(cursorInput(t, []byte(got+"\nLater notes.\n")))
	if err != nil {
		t.Fatal(err)
	}
	got2 := change(t, again, "AGENTS.md")
	if strings.Count(got2, CursorBegin) != 1 || !strings.HasPrefix(got2, orig) || !strings.HasSuffix(got2, "\nLater notes.\n") {
		t.Errorf("re-import must replace the section in place:\n%s", got2)
	}
}

func TestCursorRulesCreateAGENTSWhenAbsent(t *testing.T) {
	p, err := ParseCursor(cursorInput(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := change(t, p, "AGENTS.md"); !strings.HasPrefix(got, CursorBegin) {
		t.Errorf("new AGENTS.md starts with the section:\n%s", got)
	}
}

func TestCursorRuleSecretValueNotCopied(t *testing.T) {
	p, err := ParseCursor(cursorInput(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	all := change(t, p, "AGENTS.md") + p.Text()
	if strings.Contains(all, "not-a-real-value-123") {
		t.Fatal("a credential value from a rules file reached the plan")
	}
	if !strings.Contains(change(t, p, "AGENTS.md"), "STRIPE_SECRET_KEY=${STRIPE_SECRET_KEY}") {
		t.Error("the credential must stay as its name")
	}
	found := false
	for _, s := range p.Secrets {
		found = found || s.Name == "STRIPE_SECRET_KEY"
	}
	if !found {
		t.Errorf("secrets = %+v", p.Secrets)
	}
}

func TestCursorMCPAddsOnlyNewEntriesEnvByName(t *testing.T) {
	p, err := ParseCursor(cursorInput(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	store := change(t, p, ".rysh/mcp.json")
	if strings.Count(store, `"mine"`) != 1 {
		t.Errorf("an existing server is kept once, not imported again:\n%s", store)
	}
	for _, want := range []string{`"tracker"`, `"docs"`} {
		if !strings.Contains(store, want) {
			t.Errorf("store lacks %s:\n%s", want, store)
		}
	}
	if strings.Contains(store, "placeholder-value") || strings.Contains(p.Text(), "placeholder-value") {
		t.Fatal("an env value reached the plan")
	}
	found := false
	for _, s := range p.Secrets {
		found = found || s.Name == "TRACKER_TOKEN"
	}
	if !found {
		t.Errorf("env names listed as secrets: %+v", p.Secrets)
	}
}

func TestCursorNothingToImport(t *testing.T) {
	if _, err := ParseCursor(CursorInput{}); err == nil {
		t.Error("no rules and no mcp.json must refuse with what was looked for")
	}
}

func TestApplyAcceptsAGENTSOnlyForCursor(t *testing.T) {
	root := t.TempDir()
	if _, err := Apply(root, "tmux", []Change{{Path: "AGENTS.md", Data: []byte("x")}}, t0); err == nil {
		t.Error("only the cursor import may write AGENTS.md")
	}
	if err := os.Symlink(filepath.Join(root, "elsewhere.md"), filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(root, "cursor", []Change{{Path: "AGENTS.md", Data: []byte("x")}}, t0); err == nil {
		t.Error("a symlinked AGENTS.md must refuse")
	}
	if _, err := os.Lstat(filepath.Join(root, "elsewhere.md")); err == nil {
		t.Error("the link target was written")
	}
}

// security-lead 15487 LOW-1: a token in a rule's prose (no NAME= in front)
// must not reach AGENTS.md. The values are built here so no token-shaped
// literal sits in the source.
func TestCursorRuleTokenShapesRedacted(t *testing.T) {
	tokens := []string{
		"gh" + "p_" + strings.Repeat("a1", 18),
		"github_" + "pat_" + strings.Repeat("b2", 15),
		"AK" + "IA" + "ABCDEFGHIJKLMNOP",
		"xo" + "xb-" + "1234567890-abcdef",
		"sk-" + strings.Repeat("c3", 12),
		"Bearer " + strings.Repeat("d4", 10),
	}
	key := "-----BEGIN OPENSSH " + "PRIVATE KEY-----\n" + strings.Repeat("e5", 20) + "\n-----END OPENSSH " + "PRIVATE KEY-----"
	prose := "Deploy with the token " + tokens[0] + " and the PAT " + tokens[1] + ".\n" +
		"AWS: " + tokens[2] + "; Slack " + tokens[3] + "; OpenAI " + tokens[4] + ".\n" +
		"Call with header Authorization: " + tokens[5] + "\n" + key + "\nKeep this line.\n"
	p, err := ParseCursor(CursorInput{Rules: []NamedFile{{Label: ".cursorrules", Data: []byte(prose)}}})
	if err != nil {
		t.Fatal(err)
	}
	all := change(t, p, "AGENTS.md") + p.Text()
	for i, tok := range append(tokens, strings.Repeat("e5", 20)) {
		if strings.Contains(all, tok) {
			t.Errorf("token shape %d reached the plan", i)
		}
	}
	if !strings.Contains(all, "Keep this line.") || !strings.Contains(all, "Deploy with the token") {
		t.Errorf("the rule's own words must stay:\n%s", all)
	}
	if !strings.Contains(strings.Join(p.Notes, "\n"), "credential-shaped") {
		t.Errorf("a redaction must be noted: %q", p.Notes)
	}
}

// security-lead 15496 (optional, taken): the front-matter description is
// copied into AGENTS.md too, so it gets the same token redaction.
func TestCursorRuleDescriptionTokenRedacted(t *testing.T) {
	tok := "gh" + "p_" + strings.Repeat("f6", 18)
	mdc := "---\ndescription: Deploy rules, token " + tok + "\nalwaysApply: true\n---\nUse the deploy script.\n"
	p, err := ParseCursor(CursorInput{Rules: []NamedFile{{Label: ".cursor/rules/deploy.mdc", Data: []byte(mdc)}}})
	if err != nil {
		t.Fatal(err)
	}
	got := change(t, p, "AGENTS.md")
	if strings.Contains(got+p.Text(), tok) {
		t.Fatal("a token in the description reached the plan")
	}
	if !strings.Contains(got, "Deploy rules, token") || !strings.Contains(got, "Use the deploy script.") {
		t.Errorf("the rule's own words must stay:\n%s", got)
	}
}
