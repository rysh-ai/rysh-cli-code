// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Second-reader review of G3a (channels, 11-13): fixes 2, 4, 6 and the
// provenance half of 1.

func TestPathspecsAreLiteral(t *testing.T) {
	dir, _ := agentRepo(t)
	ctx := context.Background()
	// Tracked and modified: an untracked file is read with --no-index, which
	// takes no pathspec.
	write(t, dir, "app/[id]/page.tsx", "id v1\n")
	write(t, dir, "app/i/page.tsx", "i v1\n")
	gitT(t, dir, "add", "app")
	gitT(t, dir, "commit", "-q", "-m", "pages")
	write(t, dir, "app/[id]/page.tsx", "ONLY-ID\n")
	write(t, dir, "app/i/page.tsx", "ONLY-I\n")
	base, err := ResolveBase(ctx, dir, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	l, err := ListFiles(ctx, dir, base, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	d, err := ReadFileDiff(ctx, dir, base, "app/[id]/page.tsx", l.Token, 0, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, h := range d.Hunks {
		for _, ln := range h.Lines {
			text.WriteString(ln.T + "\n")
		}
	}
	if !strings.Contains(text.String(), "ONLY-ID") || strings.Contains(text.String(), "ONLY-I\n") {
		t.Errorf("app/[id]/page.tsx was read as a glob:\n%s", text.String())
	}
}

func TestValidateCommentRefusesControlCharacters(t *testing.T) {
	c := Comment{Path: "a.go", Side: "new", Line: 1, Body: "fine\n\tindented", Author: Author{Kind: "user", Name: "h"}}
	if err := ValidateComment(c); err != nil {
		t.Fatalf("newline and tab refused: %v", err)
	}
	bad := []func(*Comment){
		func(c *Comment) { c.Body = "copy this \x1b]52;c;ZXZpbA==\x07" },
		func(c *Comment) { c.Body = "bell\x07" },
		func(c *Comment) { c.Author.Name = "h\x1b[2J" },
		func(c *Comment) { c.Path = "a\x1b.go" },
		func(c *Comment) { c.Via = "pane\x1b[31m" },
	}
	for i, f := range bad {
		cc := c
		f(&cc)
		if err := ValidateComment(cc); err == nil {
			t.Errorf("case %d: a control character was accepted: %+q", i, cc.Body+"|"+cc.Author.Name+"|"+cc.Path+"|"+cc.Via)
		}
	}
}

func TestFileHashStaysInsideTheRepo(t *testing.T) {
	dir, _ := agentRepo(t)
	outside := t.TempDir()
	write(t, outside, "f.txt", "not the repo's")
	if err := os.Symlink(outside, filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	if _, err := FileHash(context.Background(), dir, "out/f.txt"); !errors.Is(err, ErrPathOutsideRepo) {
		t.Errorf("a path through a symlinked dir out of the repo: err = %v, want path_outside_repo", err)
	}
}

func TestStoreRecordsWhoChangedAComment(t *testing.T) {
	s := NewStore(newMemKV())
	in := okComment("x")
	in.Via = "##review from pane abcd1234"
	c, err := s.Add("p1", in)
	if err != nil {
		t.Fatal(err)
	}
	if c.Via != in.Via {
		t.Errorf("via = %q", c.Via)
	}
	if err := s.SetStateBy("p1", c.ID, "resolved", "web"); err != nil {
		t.Fatal(err)
	}
	cs, _ := s.List("p1")
	if cs[0].StateBy != "web" || cs[0].StateAt == 0 {
		t.Errorf("state change not recorded: by %q at %d", cs[0].StateBy, cs[0].StateAt)
	}
}

func TestWatcherKeepsAPaneThroughATransientError(t *testing.T) {
	w, f, got := newWatched(t)
	ctx, t0 := context.Background(), time.Unix(1_000_000, 0)
	w.Touch("p1", "a", t0)
	f.set("p1", "a")
	f.err["p1"] = errors.New("git status: signal: killed")
	w.Poll(ctx, t0.Add(2*time.Second))
	if len(w.Watching()) != 1 {
		t.Fatal("one transient git failure dropped the pane; the panel stops hearing about it")
	}
	f.err["p1"] = nil
	f.set("p1", "b")
	w.Poll(ctx, t0.Add(4*time.Second))
	w.Poll(ctx, t0.Add(6*time.Second))
	if got.get("p1") != 1 {
		t.Errorf("told %d after recovering, want 1", got.get("p1"))
	}
	f.err["p1"] = errors.New("timeout")
	for i := 0; i < 3; i++ {
		w.Poll(ctx, t0.Add(time.Duration(8+2*i)*time.Second))
	}
	if len(w.Watching()) != 0 {
		t.Error("a pane failing on every poll is still watched")
	}
}
