// SPDX-License-Identifier: Apache-2.0

// Package workspacecfg reads .rysh/workspace.yaml, the per-repository settings of a task's workspace (SC-E2,
// out/surpass-e2-design.md): the setup and archive scripts, the env copy list and the sandbox profile. It also
// does the env copy, the security-lead item (ledger 435): only the owner's list, from a trusted file, regular files
// only, never through a symlink, created 0600 and never over an existing file, and only paths git ignores in the
// worktree, so a copied .env can never be committed onto a task branch.
package workspacecfg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
)

// File is the workspace settings file, relative to the repository root.
const File = ".rysh/workspace.yaml"

const (
	// MaxCopy is the longest copy list.
	MaxCopy = 32
	// MaxCopyBytes is the largest file the copy takes.
	MaxCopyBytes = 1 << 20
	maxFileBytes = 64 << 10
)

// Config is .rysh/workspace.yaml. Every field is optional; the zero Config does nothing.
type Config struct {
	Setup   string   `yaml:"setup"`
	Archive string   `yaml:"archive"`
	Copy    []string `yaml:"copy"`
	Sandbox string   `yaml:"sandbox"`
}

// scriptRE is a plain relative path (E2-2): no spaces, quotes, shell characters or arguments.
var scriptRE = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// sandboxRE is sandbox.ValidName's pattern (not imported: sandbox imports config, which imports this package).
var sandboxRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// Parse reads and checks a workspace.yaml. Any doubt is an error: an unknown key, a script that is not a plain
// relative path, or a copy entry that could leave the repository.
func Parse(data []byte) (Config, error) {
	var c Config
	if len(bytes.TrimSpace(data)) == 0 {
		return c, nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", File, err)
	}
	for key, s := range map[string]string{"setup": c.Setup, "archive": c.Archive} {
		if s != "" && !plainPath(s) {
			return Config{}, fmt.Errorf("%s: %s %q is not a plain relative path to a script in the repository", File, key, s)
		}
	}
	if c.Sandbox != "" && !sandboxRE.MatchString(c.Sandbox) {
		return Config{}, fmt.Errorf("%s: sandbox %q is not a profile name", File, c.Sandbox)
	}
	if len(c.Copy) > MaxCopy {
		return Config{}, fmt.Errorf("%s: copy lists %d paths, at most %d", File, len(c.Copy), MaxCopy)
	}
	seen := map[string]bool{}
	for _, p := range c.Copy {
		if err := checkEntry(p); err != nil {
			return Config{}, fmt.Errorf("%s: copy: %w", File, err)
		}
		if seen[p] {
			return Config{}, fmt.Errorf("%s: copy lists %q twice", File, p)
		}
		seen[p] = true
	}
	return c, nil
}

// plainPath is a script path: the scriptRE characters, relative, not an option, no "." or ".." segment.
func plainPath(s string) bool {
	if !scriptRE.MatchString(s) || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "/") {
		return false
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// checkEntry refuses a copy entry that is not a plain relative path inside the repository and outside .git.
func checkEntry(p string) error {
	switch {
	case p == "" || p == ".":
		return fmt.Errorf("an empty path")
	case strings.ContainsAny(p, "*?[]{}\\~\x00\n"):
		return fmt.Errorf("%q: no globs, home or backslashes; name each file", p)
	case filepath.IsAbs(p) || strings.HasPrefix(p, "/"):
		return fmt.Errorf("%q is absolute", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%q is not a plain relative path", p)
		}
	}
	if p == ".git" || strings.HasPrefix(p, ".git/") {
		return fmt.Errorf("%q is inside .git", p)
	}
	return nil
}

// Load reads <root>/.rysh/workspace.yaml. A missing file is the zero Config. When the workspace is not trusted
// (WT-3) only the sandbox is kept (it can only restrict, and the caller still checks it is at least as strict as
// the session's own); setup, archive and copy are dropped with one note.
func Load(root string, trusted bool) (Config, []string, error) {
	path := filepath.Join(root, filepath.FromSlash(File))
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil, nil
	}
	if err != nil {
		return Config{}, nil, err
	}
	if !fi.Mode().IsRegular() {
		return Config{}, nil, fmt.Errorf("%s is not a regular file", File)
	}
	if fi.Size() > maxFileBytes {
		return Config{}, nil, fmt.Errorf("%s is larger than %d bytes", File, maxFileBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, nil, err
	}
	c, err := Parse(data)
	if err != nil {
		return Config{}, nil, err
	}
	if trusted {
		return c, nil, nil
	}
	var notes []string
	if c.Setup != "" || c.Archive != "" || len(c.Copy) > 0 {
		notes = append(notes, File+" is not trusted: setup, archive and copy skipped (##workspace trust)")
	}
	return Config{Sandbox: c.Sandbox}, notes, nil
}

// ScriptPaths are the setup and archive scripts a workspace.yaml names, relative to the repository root, for the
// workspace trust set (E2-1). It reads nothing outside the repository: a file that does not parse names none.
func ScriptPaths(data []byte) []string {
	c, err := Parse(data)
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range []string{c.Setup, c.Archive} {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func git(dir string, args ...string) error {
	return safegit.Command(context.Background(), append([]string{"-C", dir}, args...)...).Run()
}

// CheckScript is the run-time check of a setup or archive script (E2-2): a plain relative path to a regular file,
// reached without a symlink, that git tracks in root.
func CheckScript(root, rel string) error {
	if err := CheckScriptShape(root, rel); err != nil {
		return err
	}
	if git(root, "ls-files", "--error-unmatch", "--", rel) != nil {
		return fmt.Errorf("%s: not tracked by git", rel)
	}
	return nil
}

// CheckScriptShape is CheckScript without the git check: a plain relative
// path, no symlinked parent under root, and a regular file itself (Lstat). The
// trust preview shows a script only in this shape (TS-4, security-lead ledger
// 1074).
func CheckScriptShape(root, rel string) error {
	if !plainPath(rel) {
		return fmt.Errorf("%q is not a plain relative path", rel)
	}
	if err := walk(root, rel); err != nil {
		return err
	}
	fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s: not found", rel)
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s: not a regular file", rel)
	}
	return nil
}

// ScriptPath is the script that runs: the trusted copy in the main checkout root, by absolute path (cli-core review
// F2). The worktree's copy is checked equal to it, but an agent in the worktree could rewrite that copy between the
// check and the run; it cannot change which file this path names.
func ScriptPath(root, rel string) string {
	return filepath.Join(root, filepath.FromSlash(rel))
}

// walk refuses a path whose parent directories under root include a symlink.
func walk(root, rel string) error {
	segs := strings.Split(rel, "/")
	dir := root
	for _, seg := range segs[:len(segs)-1] {
		dir = filepath.Join(dir, seg)
		fi, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s: not found", rel)
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s: %s is a symlink", rel, strings.TrimPrefix(dir, root+string(filepath.Separator)))
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s: %s is not a directory", rel, seg)
		}
	}
	return nil
}

// Copied is one file the copy made: its path and size, never its contents.
type Copied struct {
	Path  string
	Bytes int64
}

// Refused is one copy entry that was not copied, and why.
type Refused struct {
	Path   string
	Reason string
}

// CopyEnv copies each listed file from the main checkout root into the worktree wt. Each entry is checked again
// here (the last stop), so a caller that skipped Parse copies nothing it should not.
func CopyEnv(root, wt string, list []string) ([]Copied, []Refused) {
	var copied []Copied
	var refused []Refused
	for _, p := range list {
		n, err := copyOne(root, wt, p)
		if err != nil {
			refused = append(refused, Refused{Path: p, Reason: err.Error()})
			continue
		}
		copied = append(copied, Copied{Path: p, Bytes: n})
	}
	return copied, refused
}

func copyOne(root, wt, p string) (int64, error) {
	if err := checkEntry(p); err != nil {
		return 0, err
	}
	if err := walk(root, p); err != nil {
		return 0, err
	}
	src := filepath.Join(root, filepath.FromSlash(p))
	fi, err := os.Lstat(src)
	if errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("%s: not found in the main checkout", p)
	}
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("%s: not a regular file", p)
	}
	if fi.Size() > MaxCopyBytes {
		return 0, fmt.Errorf("%s: larger than %d bytes", p, MaxCopyBytes)
	}
	if err := noSymlinkParents(wt, p); err != nil {
		return 0, err
	}
	// Without the index flag, a path git tracks is never reported ignored, so a tracked file is refused too.
	if err := git(wt, "check-ignore", "-q", "--", p); err != nil {
		return 0, fmt.Errorf("%s: not git-ignored in the worktree (a copied file must never be committed)", p)
	}
	// Both sides are opened through os.Root, so a parent swapped to a symlink after the walk above cannot lead the
	// open outside the main checkout or the worktree (cli-core review note).
	srcRoot, err := os.OpenRoot(root)
	if err != nil {
		return 0, err
	}
	defer srcRoot.Close()
	in, err := openNoFollow(srcRoot, filepath.FromSlash(p))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", p, err)
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return 0, err
	}
	if !st.Mode().IsRegular() || !os.SameFile(st, fi) {
		return 0, fmt.Errorf("%s: not a regular file (changed while copying)", p)
	}
	dstRoot, err := os.OpenRoot(wt)
	if err != nil {
		return 0, err
	}
	defer dstRoot.Close()
	if err := mkdirs(dstRoot, p); err != nil {
		return 0, err
	}
	dst := filepath.FromSlash(p)
	out, err := createExcl(dstRoot, dst)
	if errors.Is(err, os.ErrExist) {
		return 0, fmt.Errorf("%s: already exists in the worktree, kept", p)
	}
	if err != nil {
		return 0, fmt.Errorf("%s: %w", p, err)
	}
	n, err := io.Copy(out, io.LimitReader(in, MaxCopyBytes+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > MaxCopyBytes {
		err = fmt.Errorf("larger than %d bytes", MaxCopyBytes)
	}
	if err != nil {
		_ = dstRoot.Remove(dst)
		return 0, fmt.Errorf("%s: %w", p, err)
	}
	return n, nil
}

// noSymlinkParents refuses p when one of its parent directories that already exist in wt is a symlink or not a
// directory; missing ones are fine (mkdirs creates them).
func noSymlinkParents(wt, p string) error {
	segs := strings.Split(p, "/")
	dir := wt
	for _, seg := range segs[:len(segs)-1] {
		dir = filepath.Join(dir, seg)
		fi, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s: %s in the worktree is a symlink", p, seg)
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s: %s in the worktree is not a directory", p, seg)
		}
	}
	return nil
}

// mkdirs creates p's parent directories in the worktree root, refusing any that is a symlink.
func mkdirs(wt *os.Root, p string) error {
	segs := strings.Split(p, "/")
	dir := ""
	for _, seg := range segs[:len(segs)-1] {
		dir = filepath.Join(dir, seg)
		fi, err := wt.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			if err := wt.Mkdir(dir, 0o700); err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			continue
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s: %s in the worktree is a symlink", p, seg)
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s: %s in the worktree is not a directory", p, seg)
		}
	}
	return nil
}

// RemoveCopied deletes the recorded copied files from a worktree before it is removed (archive). Only regular
// files reached without a symlink are deleted; anything else is left and reported.
func RemoveCopied(wt string, paths []string) []Refused {
	var refused []Refused
	for _, p := range paths {
		if err := checkEntry(p); err != nil {
			refused = append(refused, Refused{Path: p, Reason: err.Error()})
			continue
		}
		if err := walk(wt, p); err != nil {
			if !strings.HasSuffix(err.Error(), "not found") {
				refused = append(refused, Refused{Path: p, Reason: err.Error()})
			}
			continue
		}
		dst := filepath.Join(wt, filepath.FromSlash(p))
		fi, err := os.Lstat(dst)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			refused = append(refused, Refused{Path: p, Reason: err.Error()})
			continue
		}
		if !fi.Mode().IsRegular() {
			refused = append(refused, Refused{Path: p, Reason: p + ": not a regular file, left in place"})
			continue
		}
		if err := os.Remove(dst); err != nil {
			refused = append(refused, Refused{Path: p, Reason: err.Error()})
		}
	}
	return refused
}
