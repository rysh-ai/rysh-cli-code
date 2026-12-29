// SPDX-License-Identifier: Apache-2.0

package codeowners

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The last matching line decides, as on GitHub: a later, narrower rule
// overrides an earlier, wider one, and a later wide one overrides it back.
func TestLastMatchingRuleWins(t *testing.T) {
	f := Parse([]byte(`# owners
*            @org/everyone
/api/        @org/api
*.md         @docs-writer
/api/README.md @org/api
`))
	for path, want := range map[string][]string{
		"main.go":            {"@org/everyone"},
		"api/handler.go":     {"@org/api"},
		"api/v2/routes.go":   {"@org/api"},
		"docs/guide.md":      {"@docs-writer"},
		"api/notes.md":       {"@docs-writer"},
		"api/README.md":      {"@org/api"},
		"web/api/handler.go": {"@org/everyone"},
	} {
		if got := f.Owners(path); !reflect.DeepEqual(got, want) {
			t.Errorf("Owners(%q) = %v, want %v", path, got, want)
		}
	}
}

// GitHub's pattern shapes: an unanchored name matches at any depth, a
// leading slash anchors to the root, a trailing slash means the directory's
// whole tree, "dir/*" only the files directly in it, "**" any depth.
func TestPatternShapes(t *testing.T) {
	cases := []struct {
		pattern string
		match   []string
		miss    []string
	}{
		{"*.js", []string{"a.js", "src/x/a.js"}, []string{"a.jsx", "js/a.ts"}},
		{"/build/logs/", []string{"build/logs/a.log", "build/logs/x/y"}, []string{"src/build/logs/a.log", "build/a.log"}},
		{"docs/*", []string{"docs/a.md"}, []string{"docs/sub/a.md", "x/docs/a.md"}},
		{"apps/", []string{"apps/a", "src/apps/b/c"}, []string{"apps"}},
		{"/docs", []string{"docs", "docs/a/b.md"}, []string{"x/docs/a.md"}},
		{"**/logs", []string{"logs/a", "x/y/logs/z"}, []string{"logsx/a"}},
		{"/scripts/**/deploy.sh", []string{"scripts/deploy.sh", "scripts/a/b/deploy.sh"}, []string{"x/scripts/deploy.sh"}},
		{"Makefile", []string{"Makefile", "sub/Makefile"}, []string{"Makefile.am"}},
	}
	for _, c := range cases {
		f := Parse([]byte(c.pattern + " @o\n"))
		for _, p := range c.match {
			if f.Owners(p) == nil {
				t.Errorf("%q should match %q", c.pattern, p)
			}
		}
		for _, p := range c.miss {
			if f.Owners(p) != nil {
				t.Errorf("%q should not match %q", c.pattern, p)
			}
		}
	}
}

// A matching line with no owners leaves the path with none (GitHub's way to
// carve a path out of a wider rule).
func TestNoOwnersLineClearsOwners(t *testing.T) {
	f := Parse([]byte("*  @org/everyone\n/vendor/\n"))
	if got := f.Owners("vendor/lib/a.go"); got != nil {
		t.Fatalf("Owners(vendor/...) = %v, want none", got)
	}
	if got := f.Owners("a.go"); !reflect.DeepEqual(got, []string{"@org/everyone"}) {
		t.Fatalf("Owners(a.go) = %v", got)
	}
}

// Only owner tokens of GitHub's shapes are kept: @user, @org/team or an
// e-mail. Anything else on a line (a mention of a channel, markup, control
// characters) is dropped, so a CODEOWNERS line cannot inject text into an
// approval message.
func TestBadOwnerTokensDropped(t *testing.T) {
	f := Parse([]byte("* @good @org/team dev@example.com <!channel> @bad\x07name @@x #tail\n"))
	want := []string{"@good", "@org/team", "dev@example.com"}
	if got := f.Owners("a.go"); !reflect.DeepEqual(got, want) {
		t.Fatalf("Owners = %v, want %v", got, want)
	}
}

// OwnersOf is the union for a call that touches several paths, in first-seen
// order, without repeats, at most MaxOwners.
func TestOwnersOfUnionCapped(t *testing.T) {
	f := Parse([]byte("/a/ @x @y\n/b/ @y @z\n/c/ @1 @2 @3 @4 @5 @6 @7 @8 @9 @10 @11\n"))
	if got := f.OwnersOf([]string{"a/1", "b/2", "none"}); !reflect.DeepEqual(got, []string{"@x", "@y", "@z"}) {
		t.Fatalf("OwnersOf = %v", got)
	}
	if got := f.OwnersOf([]string{"c/1"}); len(got) != MaxOwners {
		t.Fatalf("OwnersOf c = %d owners, want the cap %d", len(got), MaxOwners)
	}
	var nilFile *File
	if got := nilFile.OwnersOf([]string{"a/1"}); got != nil {
		t.Fatalf("a nil file has no owners, got %v", got)
	}
}

// Load reads the first of GitHub's three places, in its order; no file is
// no owners, not an error.
func TestLoadFindsGitHubPlacesInOrder(t *testing.T) {
	root := t.TempDir()
	if f, err := Load(root); err != nil || f != nil {
		t.Fatalf("Load(no file) = %v, %v; want nil, nil", f, err)
	}
	write := func(rel, body string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("docs/CODEOWNERS", "* @from-docs\n")
	write("CODEOWNERS", "* @from-root\n")
	f, err := Load(root)
	if err != nil || !reflect.DeepEqual(f.Owners("x"), []string{"@from-root"}) {
		t.Fatalf("root CODEOWNERS should win over docs/: %v %v", f, err)
	}
	write(".github/CODEOWNERS", "* @from-github\n")
	f, err = Load(root)
	if err != nil || !reflect.DeepEqual(f.Owners("x"), []string{"@from-github"}) {
		t.Fatalf(".github/CODEOWNERS should win: %v %v", f, err)
	}
}
