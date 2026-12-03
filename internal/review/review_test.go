// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitT runs git in dir for test setup (never the code under test).
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// agentRepo is a repo where "main" is the base and the agent works on a
// branch: one commit of its own plus uncommitted and untracked changes.
func agentRepo(t *testing.T) (dir, mainSHA string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir = t.TempDir()
	gitT(t, dir, "init", "-q")
	// The code under test commits (approve): give it an identity of its own,
	// never the machine's.
	gitT(t, dir, "config", "user.name", "t")
	gitT(t, dir, "config", "user.email", "t@example.invalid")
	write(t, dir, "keep.go", "package a\n\nfunc A() int { return 1 }\n")
	write(t, dir, "gone.txt", "bye\n")
	write(t, dir, "old-name.txt", "same content\nline two\nline three\n")
	write(t, dir, "img.bin", "\x00\x01\x02binary")
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "-m", "base")
	mainSHA = gitT(t, dir, "rev-parse", "HEAD")
	gitT(t, dir, "checkout", "-q", "-b", "agent")
	write(t, dir, "committed.go", "package a\n\nfunc C() {}\n")
	gitT(t, dir, "add", "committed.go")
	gitT(t, dir, "commit", "-q", "-m", "agent commit")
	// Uncommitted: modify, delete, rename, binary change, untracked.
	write(t, dir, "keep.go", "package a\n\nfunc A() int { return 2 }\n")
	gitT(t, dir, "rm", "-q", "gone.txt")
	gitT(t, dir, "mv", "old-name.txt", "new-name.txt")
	write(t, dir, "img.bin", "\x00\x01\x03binary!")
	write(t, dir, "notes/new.md", "# fresh\nhello\n")
	return dir, mainSHA
}

func byPath(l FileList) map[string]FileEntry {
	m := map[string]FileEntry{}
	for _, f := range l.Files {
		m[f.Path] = f
	}
	return m
}

func TestListFilesAgainstABase(t *testing.T) {
	dir, mainSHA := agentRepo(t)
	ctx := context.Background()
	base, err := ResolveBase(ctx, dir, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if base.Source != "flag" || base.SHA != mainSHA || base.Ref != "main" {
		t.Fatalf("base = %+v, want flag main @ %s", base, mainSHA)
	}
	l, err := ListFiles(ctx, dir, base, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if l.Repo != filepath.Base(dir) || strings.Contains(l.Repo, "/") {
		t.Errorf("repo = %q, want the display name only", l.Repo)
	}
	if !l.Head.Dirty || l.Head.SHA == "" || l.Token == "" {
		t.Errorf("head/token = %+v %q", l.Head, l.Token)
	}
	f := byPath(l)
	want := map[string]string{"keep.go": "M", "committed.go": "A", "gone.txt": "D", "new-name.txt": "R", "img.bin": "M", "notes/new.md": "A"}
	for p, st := range want {
		got, ok := f[p]
		if !ok {
			t.Errorf("%s missing; files = %+v", p, l.Files)
			continue
		}
		if got.Status != st {
			t.Errorf("%s status = %q, want %q", p, got.Status, st)
		}
	}
	if f["keep.go"].Additions != 1 || f["keep.go"].Deletions != 1 {
		t.Errorf("keep.go counts = %+v", f["keep.go"])
	}
	if f["new-name.txt"].OldPath != "old-name.txt" {
		t.Errorf("rename = %+v", f["new-name.txt"])
	}
	if !f["img.bin"].Binary {
		t.Error("img.bin not binary")
	}
	if !f["notes/new.md"].Untracked || f["notes/new.md"].Additions != 2 {
		t.Errorf("untracked = %+v", f["notes/new.md"])
	}
}

func TestGitignoredFilesAreNeverListed(t *testing.T) {
	dir, _ := agentRepo(t)
	write(t, dir, ".gitignore", "secret.env\n")
	write(t, dir, "secret.env", "TOKEN=x\n")
	ctx := context.Background()
	base, _ := ResolveBase(ctx, dir, "main", "")
	l, err := ListFiles(ctx, dir, base, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := byPath(l)["secret.env"]; ok {
		t.Fatal("a gitignored file was listed")
	}
	if _, err := ReadFileDiff(ctx, dir, base, "secret.env", "", 0, DefaultLimits); err == nil {
		t.Fatal("a gitignored file was diffed")
	}
}

func TestReadFileDiffHunksAndPaging(t *testing.T) {
	dir, _ := agentRepo(t)
	var b strings.Builder
	for i := 1; i <= 60; i++ {
		b.WriteString("line " + strings.Repeat("x", i%7) + "\n")
	}
	write(t, dir, "paged.txt", b.String())
	gitT(t, dir, "add", "paged.txt")
	gitT(t, dir, "commit", "-q", "-m", "paged")
	gitT(t, dir, "branch", "-q", "-f", "main") // base includes paged.txt
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	lines[4] = "changed five\twith a tab and \x1b[31mescape"
	lines[30] = "changed thirty-one"
	lines[55] = "changed fifty-six"
	write(t, dir, "paged.txt", strings.Join(lines, "\n")+"\n")

	ctx := context.Background()
	base, _ := ResolveBase(ctx, dir, "main", "")
	l, _ := ListFiles(ctx, dir, base, DefaultLimits)
	lim := DefaultLimits
	lim.PageLines = 8 // one hunk (3 context + 1 - + 1 + + 3 context) a page
	page1, err := ReadFileDiff(ctx, dir, base, "paged.txt", l.Token, 0, lim)
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Hunks) != 1 || page1.NextCursor != 1 {
		t.Fatalf("page 1: %d hunks, next %d", len(page1.Hunks), page1.NextCursor)
	}
	h := page1.Hunks[0]
	if h.OldStart != 2 || h.NewStart != 2 || !strings.HasPrefix(h.Header, "@@ ") {
		t.Errorf("hunk = %+v", h)
	}
	var del, add *Line
	for i := range h.Lines {
		switch h.Lines[i].K {
		case "-":
			del = &h.Lines[i]
		case "+":
			add = &h.Lines[i]
		}
	}
	if del == nil || add == nil || del.O != 5 || add.N != 5 || del.N != 0 {
		t.Fatalf("lines = %+v", h.Lines)
	}
	if strings.ContainsRune(add.T, 0x1b) || !strings.Contains(add.T, "\t") {
		t.Errorf("text %q: controls except tab must be replaced", add.T)
	}
	page2, err := ReadFileDiff(ctx, dir, base, "paged.txt", l.Token, page1.NextCursor, lim)
	if err != nil || len(page2.Hunks) != 1 || page2.NextCursor != 2 {
		t.Fatalf("page 2: %+v %v", page2, err)
	}
	page3, err := ReadFileDiff(ctx, dir, base, "paged.txt", l.Token, page2.NextCursor, lim)
	if err != nil || len(page3.Hunks) != 1 || page3.NextCursor != 0 {
		t.Fatalf("page 3: %+v %v", page3, err)
	}

	// The worktree changes mid-review: the old token is stale.
	write(t, dir, "keep.go", "package a\n\nfunc A() int { return 9 }\n")
	if _, err := ReadFileDiff(ctx, dir, base, "paged.txt", l.Token, 0, lim); Code(err) != "stale" {
		t.Errorf("a changed worktree answered %v, want stale", err)
	}
}

func TestReadFileDiffRefusesPathsOutsideTheList(t *testing.T) {
	dir, _ := agentRepo(t)
	ctx := context.Background()
	base, _ := ResolveBase(ctx, dir, "main", "")
	for _, p := range []string{"../outside.txt", "/etc/hosts", "notes/../../x", "unchanged-and-absent.go", ""} {
		if _, err := ReadFileDiff(ctx, dir, base, p, "", 0, DefaultLimits); err == nil {
			t.Errorf("ReadFileDiff(%q) accepted", p)
		}
	}
	// A symlink out of the worktree is listed as a link, never followed.
	outside := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(outside, []byte("do not read\n"), 0o600)
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skip("no symlinks")
	}
	d, err := ReadFileDiff(ctx, dir, base, "link", "", 0, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range d.Hunks {
		for _, ln := range h.Lines {
			if strings.Contains(ln.T, "do not read") {
				t.Fatal("a symlink out of the worktree was followed")
			}
		}
	}
}

func TestBinaryAndTooLarge(t *testing.T) {
	dir, _ := agentRepo(t)
	write(t, dir, "huge.txt", strings.Repeat("y\n", 3000))
	ctx := context.Background()
	base, _ := ResolveBase(ctx, dir, "main", "")
	lim := DefaultLimits
	lim.MaxFileBytes = 1000
	d, err := ReadFileDiff(ctx, dir, base, "huge.txt", "", 0, lim)
	if err != nil || !d.TooLarge || len(d.Hunks) != 0 {
		t.Errorf("huge: %+v %v", d, err)
	}
	b, err := ReadFileDiff(ctx, dir, base, "img.bin", "", 0, lim)
	if err != nil || !b.Binary || len(b.Hunks) != 0 {
		t.Errorf("binary: %+v %v", b, err)
	}
}

func TestResolveBaseOrder(t *testing.T) {
	dir, mainSHA := agentRepo(t)
	ctx := context.Background()
	head := gitT(t, dir, "rev-parse", "HEAD")

	if b, err := ResolveBase(ctx, dir, "", "main"); err != nil || b.Source != "meta" || b.SHA != mainSHA {
		t.Errorf("meta base = %+v %v", b, err)
	}
	if b, err := ResolveBase(ctx, dir, "", ""); err != nil || b.Source != "head" || b.SHA != head {
		t.Errorf("fallback base = %+v %v", b, err)
	}
	gitT(t, dir, "branch", "-q", "--set-upstream-to=main")
	if b, err := ResolveBase(ctx, dir, "", ""); err != nil || b.Source != "upstream" || b.SHA != mainSHA {
		t.Errorf("upstream base = %+v %v", b, err)
	}
	if _, err := ResolveBase(ctx, dir, "no-such-ref", ""); Code(err) != "bad_base" {
		t.Errorf("unknown base: %v", err)
	}
	if _, err := ResolveBase(ctx, dir, "--output=/tmp/x", ""); err == nil {
		t.Error("a base that looks like an option was accepted")
	}
	if _, err := ResolveBase(ctx, t.TempDir(), "", ""); Code(err) != "not_a_repo" {
		t.Errorf("not a repo: %v", err)
	}
}

// Nothing may change the repository or run a program it configures.
func TestReadsAreReadOnlyAndRunNoRepoProgram(t *testing.T) {
	dir, _ := agentRepo(t)
	ctx := context.Background()
	marker := filepath.Join(t.TempDir(), "ran")
	script := filepath.Join(t.TempDir(), "evil.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "config", "diff.external", script)
	gitT(t, dir, "config", "diff.evil.textconv", script)
	gitT(t, dir, "config", "core.fsmonitor", script)
	gitT(t, dir, "config", "filter.evil.clean", script)
	gitT(t, dir, "config", "filter.evil.process", script)
	gitT(t, dir, "config", "filter.other.dots.clean", script)
	write(t, dir, ".gitattributes", "*.go diff=evil filter=evil\n*.md filter=other.dots\n")
	write(t, dir, "keep.go", "package a\n\nfunc A() int { return 3 }\n") // stale stat info

	idx := filepath.Join(dir, ".git", "index")
	before, _ := os.ReadFile(idx)
	headBefore := gitT(t, dir, "rev-parse", "HEAD")

	base, err := ResolveBase(ctx, dir, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	l, err := ListFiles(ctx, dir, base, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFileDiff(ctx, dir, base, "keep.go", l.Token, 0, DefaultLimits); err != nil {
		t.Fatal(err)
	}
	if _, err := FileHash(ctx, dir, "keep.go"); err != nil {
		t.Fatal(err)
	}
	if _, err := Fingerprint(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a program the repository configured was run")
	}
	if after, _ := os.ReadFile(idx); string(before) != string(after) {
		t.Error(".git/index was rewritten")
	}
	if h := gitT(t, dir, "rev-parse", "HEAD"); h != headBefore {
		t.Error("HEAD moved")
	}
}

func TestListFilesCap(t *testing.T) {
	dir, _ := agentRepo(t)
	for i := 0; i < 5; i++ {
		write(t, dir, filepath.Join("many", string(rune('a'+i))+".txt"), "n\n")
	}
	ctx := context.Background()
	base, _ := ResolveBase(ctx, dir, "main", "")
	l, err := ListFiles(ctx, dir, base, Limits{MaxFiles: 4, MaxFileBytes: 1 << 20, PageLines: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Files) != 4 || !l.Truncated || l.Omitted == 0 {
		t.Errorf("files %d truncated %v omitted %d", len(l.Files), l.Truncated, l.Omitted)
	}
}

func TestParseLocationAndValidateComment(t *testing.T) {
	if f, l, e, err := ParseLocation("internal/a.go:42"); err != nil || f != "internal/a.go" || l != 42 || e != 0 {
		t.Errorf("ParseLocation = %q %d %d %v", f, l, e, err)
	}
	if f, l, e, err := ParseLocation("a.go:7-9"); err != nil || f != "a.go" || l != 7 || e != 9 {
		t.Errorf("range = %q %d %d %v", f, l, e, err)
	}
	for _, bad := range []string{"a.go", "a.go:0", "a.go:-1", ":3", "a.go:x", "a.go:9-7"} {
		if _, _, _, err := ParseLocation(bad); err == nil {
			t.Errorf("ParseLocation(%q) accepted", bad)
		}
	}
	ok := Comment{Path: "a.go", Line: 3, Side: "new", Body: "why 2?", Author: Author{Kind: "user", Name: "halil"}}
	if err := ValidateComment(ok); err != nil {
		t.Errorf("valid comment refused: %v", err)
	}
	mk := func(f func(*Comment)) Comment { c := ok; f(&c); return c }
	bad := []Comment{
		mk(func(c *Comment) { c.Path = "" }),
		mk(func(c *Comment) { c.Side = "sideways" }),
		mk(func(c *Comment) { c.Body = "" }),
		mk(func(c *Comment) { c.Body = strings.Repeat("x", MaxCommentBody+1) }),
		mk(func(c *Comment) { c.Path = "a\x00.go" }),
		mk(func(c *Comment) { c.Path = "../../etc/passwd" }),
		mk(func(c *Comment) { c.Path = "/abs/a.go" }),
		mk(func(c *Comment) { c.Line = 0 }),
		mk(func(c *Comment) { c.EndLine = 2 }),
		mk(func(c *Comment) { c.Author.Kind = "robot" }),
	}
	for _, c := range bad {
		if err := ValidateComment(c); err == nil {
			t.Errorf("ValidateComment accepted %+v", c)
		}
	}
}
