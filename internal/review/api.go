// SPDX-License-Identifier: Apache-2.0

package review

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
)

// gitTimeout bounds one git call.
const gitTimeout = 30 * time.Second

// gitEnv is the whole environment git gets: enough to run, nothing else. No
// credential the daemon holds reaches it, and GIT_OPTIONAL_LOCKS=0 keeps it
// from rewriting the index's stat cache — the one write a read would do.
func gitEnv() []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"LANG=C", "LC_ALL=C",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_PAGER=cat",
		// A path is a path, never a glob: app/[id]/page.tsx must not
		// match app/i/page.tsx (second-reader review 4).
		"GIT_LITERAL_PATHSPECS=1",
	}
	for _, k := range []string{"HOME", "TMPDIR"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// repo is one worktree, with the -c overrides that keep every read from
// running a program the repository configures.
type repo struct {
	top   string
	safe  []string
	env   []string  // extra environment (approve's temporary GIT_INDEX_FILE)
	stdin io.Reader // for --stdin-paths
}

// open finds the worktree that holds dir.
func open(ctx context.Context, dir string) (*repo, error) {
	if dir == "" {
		return nil, ErrNotARepo
	}
	r := &repo{top: dir, safe: []string{"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "color.ui=false"}}
	out, err := r.git(ctx, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, ErrNotARepo
	}
	r.top = strings.TrimSpace(string(out))
	// Filter drivers run on worktree files during a diff (clean, process).
	// Reading the config runs nothing; each driver found is switched off.
	if names, err := r.git(ctx, nil, "config", "--name-only", "--get-regexp", `^filter\.`); err == nil {
		seen := map[string]bool{}
		for _, key := range strings.Split(strings.TrimSpace(string(names)), "\n") {
			key = strings.TrimPrefix(key, "filter.")
			i := strings.LastIndexByte(key, '.')
			if i <= 0 || seen[key[:i]] {
				continue
			}
			name := key[:i]
			seen[name] = true
			for _, k := range []string{"clean", "smudge", "process"} {
				r.safe = append(r.safe, "-c", "filter."+name+"."+k+"=")
			}
			r.safe = append(r.safe, "-c", "filter."+name+".required=false")
		}
	}
	return r, nil
}

// git runs one read-only git command in the worktree. okCodes are exit codes
// that are not errors (git diff --no-index exits 1 when there is a diff).
func (r *repo) git(ctx context.Context, okCodes []int, args ...string) ([]byte, error) {
	var buf bytes.Buffer
	err := r.stream(ctx, &buf, okCodes, args...)
	return buf.Bytes(), err
}

func (r *repo) stream(ctx context.Context, w io.Writer, okCodes []int, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	// safegit (GT-1) adds its own guards — fsmonitor and hooks off, no
	// pager, no network transport, no ext-diff/textconv — to ours; the
	// environment stays our minimal one.
	cmd := safegit.Command(ctx, append(append([]string{}, r.safe...), args...)...)
	cmd.Dir = r.top
	cmd.Env = safegit.Environ(append(gitEnv(), r.env...))
	cmd.Stdin = r.stdin
	cmd.Stdout = w
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		for _, c := range okCodes {
			if ee.ExitCode() == c {
				return nil
			}
		}
	}
	if err != nil {
		return fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// diffFlags are the flags of every diff: never an external program, never a
// textconv, renames found.
var diffFlags = []string{"--no-ext-diff", "--no-textconv", "--no-color", "-M"}

// validRef refuses what git could read as an option or that is not one word.
func validRef(ref string) bool {
	return ref != "" && !strings.HasPrefix(ref, "-") && !strings.ContainsAny(ref, " \t\n\x00")
}

// ResolveBase finds what dir's diff is taken against: flag, else meta, else
// the branch's upstream, else origin/HEAD, else HEAD itself.
func ResolveBase(ctx context.Context, dir, flag, meta string) (Base, error) {
	r, err := open(ctx, dir)
	if err != nil {
		return Base{}, err
	}
	return r.resolveBase(ctx, flag, meta)
}

func (r *repo) resolveBase(ctx context.Context, flag, meta string) (Base, error) {
	b := Base{}
	switch {
	case strings.TrimSpace(flag) != "":
		b.Ref, b.Source = strings.TrimSpace(flag), "flag"
	case strings.TrimSpace(meta) != "":
		b.Ref, b.Source = strings.TrimSpace(meta), "meta"
	default:
		if out, err := r.git(ctx, nil, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}"); err == nil && strings.TrimSpace(string(out)) != "" {
			b.Ref, b.Source = strings.TrimSpace(string(out)), "upstream"
		} else if out, err := r.git(ctx, nil, "rev-parse", "--abbrev-ref", "origin/HEAD"); err == nil && strings.TrimSpace(string(out)) != "" && strings.TrimSpace(string(out)) != "origin/HEAD" {
			b.Ref, b.Source = strings.TrimSpace(string(out)), "origin-head"
		} else {
			b.Ref, b.Source = "HEAD", "head"
		}
	}
	if !validRef(b.Ref) {
		return Base{}, fmt.Errorf("%w: %q", ErrBadBase, b.Ref)
	}
	if _, err := r.git(ctx, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", b.Ref+"^{commit}"); err != nil {
		return Base{}, fmt.Errorf("%w: %q is not a commit here", ErrBadBase, b.Ref)
	}
	out, err := r.git(ctx, nil, "merge-base", "HEAD", b.Ref)
	if err != nil {
		return Base{}, fmt.Errorf("%w: no merge-base of HEAD and %q", ErrBadBase, b.Ref)
	}
	b.SHA = strings.TrimSpace(string(out))
	return b, nil
}

// entries lists every change (no cap) and the worktree's head and token.
func (r *repo) entries(ctx context.Context, base Base) ([]FileEntry, Head, string, error) {
	var head Head
	out, err := r.git(ctx, nil, "rev-parse", "HEAD")
	if err != nil {
		return nil, head, "", err
	}
	head.SHA = strings.TrimSpace(string(out))

	status, err := r.git(ctx, nil, append(append([]string{"diff"}, diffFlags...), "--name-status", "-z", base.SHA, "--")...)
	if err != nil {
		return nil, head, "", err
	}
	numstat, err := r.git(ctx, nil, append(append([]string{"diff"}, diffFlags...), "--numstat", "-z", base.SHA, "--")...)
	if err != nil {
		return nil, head, "", err
	}
	files := parseNameStatus(status)
	counts := parseNumstat(numstat)
	for i := range files {
		if c, ok := counts[files[i].Path]; ok {
			files[i].Additions, files[i].Deletions, files[i].Binary = c.add, c.del, c.binary
		}
	}

	untracked, err := r.git(ctx, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, head, "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00", head.SHA, base.SHA)
	if err := r.stream(ctx, h, nil, append(append([]string{"diff"}, diffFlags...), base.SHA, "--")...); err != nil {
		return nil, head, "", err
	}
	for _, p := range splitZ(untracked) {
		e := FileEntry{Path: p, Status: "A", Untracked: true}
		// One git per untracked file: only for files the list can show
		// (second-reader review 5); the rest are counted, not measured.
		if len(files) >= DefaultLimits.MaxFiles {
			files = append(files, e)
			if fi, err := os.Lstat(filepath.Join(r.top, filepath.FromSlash(p))); err == nil {
				fmt.Fprintf(h, "u\x00%s\x00%d\x00%d\x00", p, fi.Size(), fi.ModTime().UnixNano())
			}
			continue
		}
		if ns, err := r.git(ctx, []int{1}, append(append([]string{"diff", "--no-index"}, diffFlags...), "--numstat", "-z", "--", os.DevNull, p)...); err == nil {
			for _, c := range parseNumstat(ns) {
				e.Additions, e.Deletions, e.Binary = c.add, c.del, c.binary
			}
		}
		files = append(files, e)
		// Size and mtime, not content: enough to notice an edit.
		if fi, err := os.Lstat(filepath.Join(r.top, filepath.FromSlash(p))); err == nil {
			fmt.Fprintf(h, "u\x00%s\x00%d\x00%d\x00", p, fi.Size(), fi.ModTime().UnixNano())
		}
	}
	if _, err := r.git(ctx, []int{}, append(append([]string{"diff"}, diffFlags...), "--quiet", "HEAD", "--")...); err != nil {
		head.Dirty = true
	}
	if len(splitZ(untracked)) > 0 {
		head.Dirty = true
	}
	return files, head, hex.EncodeToString(h.Sum(nil))[:32], nil
}

// ListFiles is diff_files for the worktree at dir against base.
func ListFiles(ctx context.Context, dir string, base Base, lim Limits) (FileList, error) {
	r, err := open(ctx, dir)
	if err != nil {
		return FileList{}, err
	}
	files, head, token, err := r.entries(ctx, base)
	if err != nil {
		return FileList{}, err
	}
	l := FileList{Repo: filepath.Base(r.top), Dir: r.top, Base: base, Head: head, Token: token, Files: files}
	if lim.MaxFiles > 0 && len(files) > lim.MaxFiles {
		l.Files, l.Omitted, l.Truncated = files[:lim.MaxFiles], len(files)-lim.MaxFiles, true
	}
	if l.Files == nil {
		l.Files = []FileEntry{}
	}
	return l, nil
}

// cleanRel normalises a repo-relative path, or refuses it.
func cleanRel(p string) (string, error) {
	if p == "" || len(p) > MaxPathLen || strings.ContainsRune(p, 0) || strings.HasPrefix(p, "/") || filepath.IsAbs(p) {
		return "", ErrPathOutsideRepo
	}
	c := path.Clean(filepath.ToSlash(p))
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", ErrPathOutsideRepo
	}
	return c, nil
}

// ReadFileDiff is diff_file: path's hunks from cursor, one page. A non-empty
// token that no longer matches the worktree answers ErrStale.
func ReadFileDiff(ctx context.Context, dir string, base Base, p, token string, cursor int, lim Limits) (FileDiff, error) {
	rel, err := cleanRel(p)
	if err != nil {
		return FileDiff{}, err
	}
	r, err := open(ctx, dir)
	if err != nil {
		return FileDiff{}, err
	}
	files, _, cur, err := r.entries(ctx, base)
	if err != nil {
		return FileDiff{}, err
	}
	if token != "" && token != cur {
		return FileDiff{}, ErrStale
	}
	var entry *FileEntry
	for i := range files {
		if files[i].Path == rel {
			entry = &files[i]
			break
		}
	}
	if entry == nil {
		return FileDiff{}, ErrNotInDiff // unchanged, gitignored, or not in this worktree
	}
	d := FileDiff{Path: rel, Token: cur, Hunks: []Hunk{}}
	if entry.Binary {
		d.Binary = true
		return d, nil
	}
	var args []string
	okCodes := []int(nil)
	if entry.Untracked {
		args = append(append([]string{"diff", "--no-index"}, diffFlags...), "--", os.DevNull, rel)
		okCodes = []int{1}
	} else {
		args = append(append([]string{"diff"}, diffFlags...), base.SHA, "--")
		if entry.OldPath != "" {
			args = append(args, entry.OldPath)
		}
		args = append(args, rel)
	}
	max := lim.MaxFileBytes
	if max <= 0 {
		max = DefaultLimits.MaxFileBytes
	}
	lw := &limitWriter{max: max}
	if err := r.stream(ctx, lw, okCodes, args...); err != nil && !lw.over {
		return FileDiff{}, err
	}
	if lw.over {
		d.TooLarge = true
		return d, nil
	}
	hunks := parseHunks(lw.buf.String())
	if cursor < 0 || (cursor > 0 && cursor >= len(hunks)) {
		return FileDiff{}, fmt.Errorf("cursor %d out of range", cursor)
	}
	page := lim.PageLines
	if page <= 0 {
		page = DefaultLimits.PageLines
	}
	n := 0
	for i := cursor; i < len(hunks); i++ {
		if len(d.Hunks) > 0 && n+len(hunks[i].Lines) > page {
			d.NextCursor = i
			break
		}
		d.Hunks = append(d.Hunks, hunks[i])
		n += len(hunks[i].Lines)
	}
	return d, nil
}

// limitWriter keeps up to max bytes and notes that more came.
type limitWriter struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if w.over {
		return len(p), nil
	}
	if w.buf.Len()+len(p) > w.max {
		w.over = true
		return len(p), nil
	}
	return w.buf.Write(p)
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// parseHunks turns one file's unified diff into hunks with line numbers.
func parseHunks(patch string) []Hunk {
	var hunks []Hunk
	var cur *Hunk
	o, n := 0, 0
	for _, raw := range strings.Split(patch, "\n") {
		if m := hunkHeader.FindStringSubmatch(raw); m != nil {
			hunks = append(hunks, Hunk{Header: safeText(raw)})
			cur = &hunks[len(hunks)-1]
			cur.OldStart, cur.OldLines = atoiDef(m[1], 0), atoiDef(m[2], 1)
			cur.NewStart, cur.NewLines = atoiDef(m[3], 0), atoiDef(m[4], 1)
			o, n = cur.OldStart, cur.NewStart
			continue
		}
		if cur == nil || raw == "" {
			continue
		}
		switch raw[0] {
		case ' ':
			cur.Lines = append(cur.Lines, Line{K: " ", O: o, N: n, T: safeText(raw[1:])})
			o++
			n++
		case '-':
			cur.Lines = append(cur.Lines, Line{K: "-", O: o, T: safeText(raw[1:])})
			o++
		case '+':
			cur.Lines = append(cur.Lines, Line{K: "+", N: n, T: safeText(raw[1:])})
			n++
		}
		// "\ No newline at end of file" and anything else carries no line.
	}
	return hunks
}

func atoiDef(s string, def int) int {
	if s == "" {
		return def
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return v
}

// safeText is diff text the panel can render as text: valid UTF-8, and every
// control character but tab replaced.
// hasControl reports a control character in s; with text, newline and tab
// are allowed (and a CR before a newline).
func hasControl(s string, text bool) bool {
	for _, r := range strings.ReplaceAll(s, "\r\n", "\n") {
		if unicode.IsControl(r) && !(text && (r == '\n' || r == '\t')) {
			return true
		}
	}
	return false
}

// Printable is safeText for a single line a terminal will show: every
// control character (tab and newline included) becomes U+FFFD.
func Printable(s string) string {
	return strings.ReplaceAll(safeText(s), "\t", "\uFFFD")
}

func safeText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	return strings.Map(func(r rune) rune {
		if r != '\t' && unicode.IsControl(r) {
			return '�'
		}
		return r
	}, s)
}

func splitZ(b []byte) []string {
	var out []string
	for _, s := range strings.Split(string(b), "\x00") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// parseNameStatus reads `git diff --name-status -z`.
func parseNameStatus(b []byte) []FileEntry {
	f := strings.Split(string(b), "\x00")
	var out []FileEntry
	for i := 0; i < len(f); i++ {
		code := f[i]
		if code == "" {
			continue
		}
		switch code[0] {
		case 'R', 'C':
			if i+2 >= len(f) {
				return out
			}
			st := "R"
			if code[0] == 'C' {
				st = "A"
			}
			out = append(out, FileEntry{Path: f[i+2], OldPath: f[i+1], Status: st})
			i += 2
		default:
			if i+1 >= len(f) {
				return out
			}
			st := map[byte]string{'A': "A", 'D': "D", 'M': "M", 'T': "M"}[code[0]]
			if st == "" {
				st = "M"
			}
			out = append(out, FileEntry{Path: f[i+1], Status: st})
			i++
		}
	}
	return out
}

type numCount struct {
	add, del int
	binary   bool
}

// parseNumstat reads `git diff --numstat -z`, keyed by the new path.
func parseNumstat(b []byte) map[string]numCount {
	out := map[string]numCount{}
	f := strings.Split(string(b), "\x00")
	for i := 0; i < len(f); i++ {
		parts := strings.SplitN(f[i], "\t", 3)
		if len(parts) != 3 {
			continue
		}
		c := numCount{}
		if parts[0] == "-" && parts[1] == "-" {
			c.binary = true
		} else {
			c.add, _ = strconv.Atoi(parts[0])
			c.del, _ = strconv.Atoi(parts[1])
		}
		p := parts[2]
		if p == "" { // a rename: old and new path follow
			if i+2 >= len(f) {
				break
			}
			p = f[i+2]
			i += 2
		}
		out[p] = c
	}
	return out
}

// ParseLocation splits "<file>:<line>" or "<file>:<line>-<end>".
func ParseLocation(s string) (string, int, int, error) {
	i := strings.LastIndexByte(s, ':')
	if i <= 0 || i == len(s)-1 {
		return "", 0, 0, fmt.Errorf("want <file>:<line>, got %q", s)
	}
	file, spec := s[:i], s[i+1:]
	start, end := spec, ""
	if j := strings.IndexByte(spec, '-'); j > 0 {
		start, end = spec[:j], spec[j+1:]
	}
	line, err := strconv.Atoi(start)
	if err != nil || line < 1 {
		return "", 0, 0, fmt.Errorf("line must be a number >= 1 in %q", s)
	}
	last := 0
	if end != "" {
		if last, err = strconv.Atoi(end); err != nil || last < line {
			return "", 0, 0, fmt.Errorf("end line must be >= %d in %q", line, s)
		}
	}
	return file, line, last, nil
}

// ValidateComment checks a new comment before it is stored.
func ValidateComment(c Comment) error {
	whole := c.Blocking && c.Path == "" && c.Line == 0 && c.EndLine == 0 // a whole-change todo (SC-C2)
	if !whole {
		if _, err := cleanRel(c.Path); err != nil {
			return fmt.Errorf("path %q: %w", c.Path, err)
		}
	}
	// No control characters anywhere a terminal or the agent will show
	// (second-reader review 2); a body may hold newlines and tabs.
	for name, v := range map[string]string{"path": c.Path, "author name": c.Author.Name, "via": c.Via, "state_by": c.StateBy} {
		if hasControl(v, false) {
			return fmt.Errorf("%s must not hold control characters", name)
		}
	}
	if hasControl(c.Body, true) {
		return errors.New("body must not hold control characters (newline and tab are fine)")
	}
	if !whole && c.Side != "old" && c.Side != "new" {
		return fmt.Errorf("side must be old or new, got %q", c.Side)
	}
	if !whole && (c.Line < 1 || (c.EndLine != 0 && c.EndLine < c.Line)) {
		return fmt.Errorf("bad line range %d-%d", c.Line, c.EndLine)
	}
	if strings.TrimSpace(c.Body) == "" || len(c.Body) > MaxCommentBody || strings.ContainsRune(c.Body, 0) {
		return fmt.Errorf("body must be 1..%d bytes of text", MaxCommentBody)
	}
	if c.Author.Kind != "user" && c.Author.Kind != "agent" {
		return fmt.Errorf("author kind must be user or agent, got %q", c.Author.Kind)
	}
	if len(c.Author.Name) > 200 {
		return errors.New("author name too long")
	}
	return nil
}

// FileHash is the content hash of path in dir's working tree as git sees it
// ("" for a deleted file): what makes a comment outdated when it changes.
func FileHash(ctx context.Context, dir, p string) (string, error) {
	rel, err := cleanRel(p)
	if err != nil {
		return "", err
	}
	r, err := open(ctx, dir)
	if err != nil {
		return "", err
	}
	full := filepath.Join(r.top, filepath.FromSlash(rel))
	// A directory on the way may be a symlink out of the worktree: resolve
	// the parent and keep it inside (second-reader review 6).
	parent, err := filepath.EvalSymlinks(filepath.Dir(full))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	top, err := filepath.EvalSymlinks(r.top)
	if err != nil {
		return "", err
	}
	if parent != top && !strings.HasPrefix(parent, top+string(filepath.Separator)) {
		return "", ErrPathOutsideRepo
	}
	fi, err := os.Lstat(full)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err == nil && fi.Mode()&os.ModeSymlink != 0 {
		// hash-object would follow the link out of the worktree: hash the
		// link itself.
		target, err := os.Readlink(full)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256([]byte("link\x00" + target))
		return "link:" + hex.EncodeToString(sum[:])[:40], nil
	}
	out, err := r.git(ctx, nil, "hash-object", "--no-filters", "--", rel)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// HeadSHA is the worktree's HEAD.
func HeadSHA(ctx context.Context, dir string) (string, error) {
	r, err := open(ctx, dir)
	if err != nil {
		return "", err
	}
	out, err := r.git(ctx, nil, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
