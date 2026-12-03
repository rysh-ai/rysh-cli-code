// SPDX-License-Identifier: Apache-2.0

// Package skills makes the rysh skills the client bundles (rysh-ai/rysh-skills
// at internal/skillsbundle's PIN) available to the agents a user runs: Claude
// Code (~/.claude/skills/<name>) and Codex (${CODEX_HOME:-~/.codex}/skills/<name>).
// Row SK, rr-order-206; security-lead ledger 388 SKL-3..7.
//
// It writes only where it may:
//   - a skill dir that does not exist, or one that carries its own
//     .rysh-managed marker and is unedited (the marker lists every file's
//     hash); an edited marked dir is reported and kept unless the user passes
//     --force; a dir without the marker is the user's and is never touched;
//   - every path component below the user's home (or CODEX_HOME's parent) is
//     lstat'ed, and a symlink anywhere is refused: nothing is written or
//     deleted through a link;
//   - files are created O_EXCL|O_NOFOLLOW in a fresh temp dir beside the
//     target, then renamed into place; modes are 0644, or 0755 where the pin
//     has an exec bit;
//   - it deletes only temp dirs it made and marked dirs it is replacing or
//     removing.
//
// No network: everything comes from the embedded tar.
package skills

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/skillsbundle"
)

// MarkerName is the file that makes a skill dir rysh's own.
const MarkerName = ".rysh-managed"

// States a result reports.
const (
	StateInstalled      = "installed"
	StateUpdated        = "updated"
	StateCurrent        = "current"
	StateOutdated       = "outdated"
	StateAbsent         = "absent"
	StateRemoved        = "removed"
	StateUserCopy       = "user copy (not rysh's; left as is)"
	StateModified       = "edited since rysh installed it (kept; --force replaces it)"
	StateRefusedSymlink = "refused: a symlink in the path"
	StateNoTarget       = "skipped: the agent's config dir does not exist"
	StateError          = "error"
	StateUnsupported    = "not supported on Windows yet; nothing was written"
)

// errUnsupported is the refusal of every write path where writesSupported
// is false.
var errUnsupported = ErrUnsupported

// ErrUnsupported is the message every refused write path gives.
var ErrUnsupported = errors.New("rysh skills install is not supported on Windows yet; nothing was written")

var commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// File is one bundled file, its path relative to the skill dir.
type File struct {
	Path string
	Exec bool
	Data []byte
}

// Skill is one bundled skill.
type Skill struct {
	Name  string
	Files []File
}

// Bundle is the bundled skills at one rysh-skills commit.
type Bundle struct {
	Commit string
	Skills []Skill
}

// Marker is the content of .rysh-managed.
type Marker struct {
	ManagedBy   string            `json:"managed_by"`
	Skill       string            `json:"skill"`
	Commit      string            `json:"skills_commit"`
	RyshVersion string            `json:"rysh_version,omitempty"`
	Files       map[string]string `json:"files"` // path -> sha256 hex
}

// Embedded is the bundle compiled into this client.
func Embedded() (*Bundle, error) {
	return Parse(skillsbundle.Pin(), skillsbundle.Tar())
}

// Parse reads a git-archive tar of skills/: its pax comment must be commit,
// and it may hold only directories and regular files under skills/<name>/.
func Parse(commit string, data []byte) (*Bundle, error) {
	if !commitRE.MatchString(commit) {
		return nil, fmt.Errorf("skills bundle: pin %q is not a 40-hex commit", commit)
	}
	tr := tar.NewReader(bytes.NewReader(data))
	byName := map[string]*Skill{}
	sawCommit := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("skills bundle: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			if h.PAXRecords["comment"] != commit {
				return nil, errors.New("skills bundle: the tar is not from the pinned commit")
			}
			sawCommit = true
			continue
		}
		name := h.Name
		if strings.HasPrefix(name, "/") || strings.Contains("/"+name+"/", "/../") || path.Clean(name) != strings.TrimSuffix(name, "/") {
			return nil, fmt.Errorf("skills bundle: bad path %q", name)
		}
		rel := strings.TrimPrefix(strings.TrimSuffix(name, "/"), "skills/")
		if !strings.HasPrefix(name, "skills/") || rel == "" {
			if strings.TrimSuffix(name, "/") == "skills" && h.Typeflag == tar.TypeDir {
				continue
			}
			return nil, fmt.Errorf("skills bundle: %q is outside skills/", name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return nil, fmt.Errorf("skills bundle: %q is not a regular file", name)
		}
		skill, file, ok := strings.Cut(rel, "/")
		if !ok || skill == "" || file == "" || strings.HasPrefix(skill, ".") {
			return nil, fmt.Errorf("skills bundle: %q is not inside a skill dir", name)
		}
		if path.Base(file) == MarkerName {
			return nil, fmt.Errorf("skills bundle: %q uses the marker name", name)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("skills bundle: %w", err)
		}
		s := byName[skill]
		if s == nil {
			s = &Skill{Name: skill}
			byName[skill] = s
		}
		s.Files = append(s.Files, File{Path: file, Exec: h.Mode&0o111 != 0, Data: body})
	}
	if !sawCommit {
		return nil, errors.New("skills bundle: the tar names no commit")
	}
	b := &Bundle{Commit: commit}
	for _, s := range byName {
		sort.Slice(s.Files, func(i, j int) bool { return s.Files[i].Path < s.Files[j].Path })
		b.Skills = append(b.Skills, *s)
	}
	sort.Slice(b.Skills, func(i, j int) bool { return b.Skills[i].Name < b.Skills[j].Name })
	if len(b.Skills) == 0 {
		return nil, errors.New("skills bundle: no skills")
	}
	return b, nil
}

func (s Skill) hashes() map[string]string {
	m := make(map[string]string, len(s.Files))
	for _, f := range s.Files {
		sum := sha256.Sum256(f.Data)
		m[f.Path] = hex.EncodeToString(sum[:])
	}
	return m
}

// Target is one agent's skills dir.
type Target struct {
	Name string // "claude" or "codex"
	base string // trusted: the real path of the dir Root sits in
	Root string // e.g. ~/.claude (must be a real dir, not a link)
	Dir  string // Root/skills
}

// DefaultTargets are ~/.claude/skills and ${CODEX_HOME:-~/.codex}/skills.
// home (and CODEX_HOME's parent) are resolved once; every component below
// them is checked with lstat on each use.
func DefaultTargets(home, codexHome string) ([]Target, error) {
	if home == "" {
		return nil, errors.New("skills: no home dir")
	}
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil, fmt.Errorf("skills: home: %w", err)
	}
	ts := []Target{{Name: "claude", base: realHome, Root: filepath.Join(realHome, ".claude")}}
	if codexHome != "" {
		if !filepath.IsAbs(codexHome) {
			return nil, errors.New("skills: CODEX_HOME is not an absolute path")
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(filepath.Clean(codexHome)))
		if err != nil {
			return nil, fmt.Errorf("skills: CODEX_HOME: %w", err)
		}
		ts = append(ts, Target{Name: "codex", base: parent, Root: filepath.Join(parent, filepath.Base(codexHome))})
	} else {
		ts = append(ts, Target{Name: "codex", base: realHome, Root: filepath.Join(realHome, ".codex")})
	}
	for i := range ts {
		ts[i].Dir = filepath.Join(ts[i].Root, "skills")
	}
	return ts, nil
}

// Result is what happened to one skill in one target. It never carries file
// contents.
type Result struct {
	Target, Skill, Path, State, Detail string
}

// Options for Install.
type Options struct {
	// Force replaces a marked dir the user edited (never an unmarked one).
	Force bool
	// CreateRoots creates a missing ~/.claude or Codex root (an explicit
	// `rysh skills install`); the automatic path never does.
	CreateRoots bool
	RyshVersion string
}

// errSymlink marks a refused link.
var errSymlink = errors.New("symlink")

// checkDir lstat's p: (true, nil) a real dir, (false, nil) missing,
// errSymlink a link, another error anything else.
func checkDir(p string) (bool, error) {
	info, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return false, errSymlink
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%s is not a directory", p)
	}
	return true, nil
}

// prepare makes sure Root and Dir are real dirs (creating Dir, and Root only
// with create). ok false + state says why the target is skipped.
func (t Target) prepare(create bool) (state string, err error) {
	for _, p := range []string{t.Root, t.Dir} {
		rel, rerr := filepath.Rel(t.base, p)
		if rerr != nil || strings.HasPrefix(rel, "..") {
			return StateError, fmt.Errorf("%s is outside %s", p, t.base)
		}
		ok, err := checkDir(p)
		if errors.Is(err, errSymlink) {
			return StateRefusedSymlink, nil
		}
		if err != nil {
			return StateError, err
		}
		if ok {
			continue
		}
		if p == t.Root && !create {
			return StateNoTarget, nil
		}
		if err := os.Mkdir(p, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return StateError, err
		}
		if ok, err := checkDir(p); !ok || err != nil {
			return StateRefusedSymlink, nil
		}
	}
	return "", nil
}

// inspect reads a skill dir: missing, a link, unmarked, or marked (with
// whether its files still match the marker).
type dirState int

const (
	dsMissing dirState = iota
	dsLink
	dsUser
	dsMarked
)

func inspect(dir string) (dirState, *Marker, bool, error) {
	ok, err := checkDir(dir)
	if errors.Is(err, errSymlink) {
		return dsLink, nil, false, nil
	}
	if err != nil {
		return dsUser, nil, false, err
	}
	if !ok {
		return dsMissing, nil, false, nil
	}
	mp := filepath.Join(dir, MarkerName)
	info, err := os.Lstat(mp)
	if err != nil || !info.Mode().IsRegular() {
		return dsUser, nil, false, nil
	}
	raw, err := readNoFollow(mp)
	if err != nil {
		return dsUser, nil, false, nil
	}
	var m Marker
	if json.Unmarshal(raw, &m) != nil || m.ManagedBy != "rysh" || m.Files == nil {
		return dsUser, nil, false, nil
	}
	return dsMarked, &m, unedited(dir, m.Files), nil
}

// unedited is true when dir holds exactly the marker's files with their
// hashes, plus the marker, and nothing that is not a dir or regular file.
func unedited(dir string, want map[string]string) bool {
	seen := 0
	clean := true
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			clean = false
			return filepath.SkipAll
		}
		if p == dir {
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			clean = false
			return filepath.SkipAll
		}
		if info.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if rel == MarkerName {
			return nil
		}
		if !info.Mode().IsRegular() {
			clean = false
			return filepath.SkipAll
		}
		h, ok := want[rel]
		if !ok {
			clean = false
			return filepath.SkipAll
		}
		body, err := readNoFollow(p)
		if err != nil {
			clean = false
			return filepath.SkipAll
		}
		sum := sha256.Sum256(body)
		if hex.EncodeToString(sum[:]) != h {
			clean = false
			return filepath.SkipAll
		}
		seen++
		return nil
	})
	return clean && seen == len(want)
}

func readNoFollow(p string) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// writeSkill writes s into a fresh temp dir inside parent and returns it.
// fileMode maps the exec bit to a mode; dirMode is the subdir mode.
func writeSkill(parent string, s Skill, marker *Marker, fileMode func(bool) os.FileMode, dirMode os.FileMode) (string, error) {
	tmp, err := os.MkdirTemp(parent, "."+s.Name+".rysh-tmp-")
	if err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		_ = makeWritable(tmp)
		_ = os.RemoveAll(tmp)
		return "", err
	}
	write := func(rel string, data []byte, mode os.FileMode) error {
		p := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o600)
		if err != nil {
			return err
		}
		if _, err := f.Write(data); err != nil {
			f.Close()
			return err
		}
		if err := f.Chmod(mode); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	}
	for _, f := range s.Files {
		if err := write(f.Path, f.Data, fileMode(f.Exec)); err != nil {
			return fail(err)
		}
	}
	if marker != nil {
		raw, _ := json.MarshalIndent(marker, "", "  ")
		if err := write(MarkerName, append(raw, '\n'), fileMode(false)); err != nil {
			return fail(err)
		}
	}
	// Dirs last, deepest first, so a read-only mode does not stop the writes.
	var dirs []string
	_ = filepath.WalkDir(tmp, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chmod(dirs[i], dirMode); err != nil {
			return fail(err)
		}
	}
	return tmp, nil
}

func installMode(exec bool) os.FileMode {
	if exec {
		return 0o755
	}
	return 0o644
}

// replace swaps dest (a marked dir, or nothing) for tmp.
func replace(tmp, dest string, hadOld bool) error {
	if !hadOld {
		if _, err := os.Lstat(dest); err == nil {
			_ = os.RemoveAll(tmp)
			return fmt.Errorf("%s appeared while installing", dest)
		}
		if err := os.Rename(tmp, dest); err != nil {
			_ = os.RemoveAll(tmp)
			return err
		}
		return nil
	}
	old, err := os.MkdirTemp(filepath.Dir(dest), "."+filepath.Base(dest)+".rysh-old-")
	if err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	_ = os.Remove(old) // a free name in the same dir
	if err := os.Rename(dest, old); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Rename(old, dest)
		_ = os.RemoveAll(tmp)
		return err
	}
	_ = makeWritable(old)
	return os.RemoveAll(old)
}

// removeMarked moves a marked dir aside in its own parent, then deletes it.
func removeMarked(dest string) error {
	old, err := os.MkdirTemp(filepath.Dir(dest), "."+filepath.Base(dest)+".rysh-old-")
	if err != nil {
		return err
	}
	_ = os.Remove(old)
	if err := os.Rename(dest, old); err != nil {
		return err
	}
	_ = makeWritable(old)
	return os.RemoveAll(old)
}

// Install makes every bundled skill available in every target.
func Install(b *Bundle, ts []Target, o Options) []Result {
	var out []Result
	if !writesSupported {
		for _, t := range ts {
			for _, s := range b.Skills {
				out = append(out, Result{Target: t.Name, Skill: s.Name, Path: filepath.Join(t.Dir, s.Name), State: StateUnsupported})
			}
		}
		return out
	}
	for _, t := range ts {
		state, err := t.prepare(o.CreateRoots)
		for _, s := range b.Skills {
			dest := filepath.Join(t.Dir, s.Name)
			r := Result{Target: t.Name, Skill: s.Name, Path: dest}
			if state != "" {
				r.State = state
				if err != nil {
					r.Detail = err.Error()
				}
				out = append(out, r)
				continue
			}
			out = append(out, installOne(t, s, b.Commit, dest, o))
		}
	}
	return out
}

func installOne(t Target, s Skill, commit, dest string, o Options) Result {
	r := Result{Target: t.Name, Skill: s.Name, Path: dest}
	ds, m, clean, err := inspect(dest)
	switch {
	case err != nil:
		r.State, r.Detail = StateError, err.Error()
		return r
	case ds == dsLink:
		r.State = StateRefusedSymlink
		return r
	case ds == dsUser:
		r.State = StateUserCopy
		return r
	case ds == dsMarked && m.Commit == commit && clean:
		r.State = StateCurrent
		return r
	case ds == dsMarked && !clean && !o.Force:
		r.State = StateModified
		return r
	}
	marker := &Marker{ManagedBy: "rysh", Skill: s.Name, Commit: commit, RyshVersion: o.RyshVersion, Files: s.hashes()}
	tmp, err := writeSkill(t.Dir, s, marker, installMode, 0o755)
	if err != nil {
		r.State, r.Detail = StateError, err.Error()
		return r
	}
	if err := replace(tmp, dest, ds == dsMarked); err != nil {
		r.State, r.Detail = StateError, err.Error()
		return r
	}
	r.State = StateInstalled
	if ds == dsMarked {
		r.State = StateUpdated
	}
	return r
}

// Remove deletes the named skills (all marked ones when names is empty) from
// every target: only dirs with rysh's marker, and an edited one only with
// force.
func Remove(ts []Target, names []string, force bool) []Result {
	var out []Result
	if !writesSupported {
		for _, t := range ts {
			out = append(out, Result{Target: t.Name, Path: t.Dir, State: StateUnsupported})
		}
		return out
	}
	for _, t := range ts {
		if ok, err := checkDir(t.Dir); err != nil || !ok {
			continue
		}
		if ok, err := checkDir(t.Root); err != nil || !ok {
			continue
		}
		list := names
		if len(list) == 0 {
			ents, _ := os.ReadDir(t.Dir)
			for _, e := range ents {
				if !strings.HasPrefix(e.Name(), ".") {
					list = append(list, e.Name())
				}
			}
		}
		for _, n := range list {
			dest := filepath.Join(t.Dir, n)
			r := Result{Target: t.Name, Skill: n, Path: dest}
			if n == "" || strings.ContainsAny(n, `/\`) || n == "." || n == ".." {
				r.State, r.Detail = StateError, "not a skill name"
				out = append(out, r)
				continue
			}
			ds, _, clean, err := inspect(dest)
			switch {
			case err != nil:
				r.State, r.Detail = StateError, err.Error()
			case ds == dsMissing:
				if len(names) == 0 {
					continue
				}
				r.State = StateAbsent
			case ds == dsLink:
				r.State = StateRefusedSymlink
			case ds == dsUser:
				r.State = StateUserCopy
			case !clean && !force:
				r.State = StateModified
			default:
				if err := removeMarked(dest); err != nil {
					r.State, r.Detail = StateError, err.Error()
				} else {
					r.State = StateRemoved
				}
			}
			out = append(out, r)
		}
	}
	return out
}

// Status reports every bundled skill in every target. No file contents.
func Status(b *Bundle, ts []Target) []Result {
	var out []Result
	for _, t := range ts {
		for _, s := range b.Skills {
			dest := filepath.Join(t.Dir, s.Name)
			r := Result{Target: t.Name, Skill: s.Name, Path: dest}
			root, rerr := checkDir(t.Root)
			_, derr := checkDir(t.Dir)
			switch {
			case errors.Is(rerr, errSymlink) || errors.Is(derr, errSymlink):
				r.State = StateRefusedSymlink
			case !root:
				r.State = StateNoTarget
			default:
				ds, m, clean, err := inspect(dest)
				switch {
				case err != nil:
					r.State, r.Detail = StateError, err.Error()
				case ds == dsMissing:
					r.State = StateAbsent
				case ds == dsLink:
					r.State = StateRefusedSymlink
				case ds == dsUser:
					r.State = StateUserCopy
				case !clean:
					r.State = StateModified
				case m.Commit == b.Commit:
					r.State = StateCurrent
				default:
					r.State, r.Detail = StateOutdated, "installed from rysh-skills "+short(m.Commit)
				}
			}
			out = append(out, r)
		}
	}
	return out
}

func short(c string) string {
	if len(c) > 12 {
		return c[:12]
	}
	return c
}

func readOnlyMode(exec bool) os.FileMode {
	if exec {
		return 0o555
	}
	return 0o444
}

// ReadOnlyCopy puts the bundle at <dir>/<commit>/<skill>/..., user-owned and
// read-only (files 0444/0555, dirs 0555), and returns that absolute path: the
// value of RYSH_SKILLS_DIR. dir must be a real dir path (no links in it below
// its parent); an existing complete copy is reused.
func ReadOnlyCopy(b *Bundle, dir string) (string, error) {
	if !writesSupported {
		return "", errUnsupported
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	abs = filepath.Join(parent, filepath.Base(abs))
	ok, err := checkDir(abs)
	if err != nil {
		return "", fmt.Errorf("skills copy: %s: %w", abs, err)
	}
	if !ok {
		if err := os.Mkdir(abs, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		if ok, err := checkDir(abs); !ok || err != nil {
			return "", fmt.Errorf("skills copy: %s is not a real dir", abs)
		}
	}
	final := filepath.Join(abs, b.Commit)
	if ok, err := checkDir(final); err != nil {
		return "", fmt.Errorf("skills copy: %s: %w", final, err)
	} else if ok {
		if copyComplete(final, b) {
			return final, nil
		}
		// Ours by its path; make it writable and rebuild it.
		_ = makeWritable(final)
		if err := os.RemoveAll(final); err != nil {
			return "", err
		}
	}
	tmp, err := os.MkdirTemp(abs, "."+b.Commit[:12]+".rysh-tmp-")
	if err != nil {
		return "", err
	}
	for _, s := range b.Skills {
		sub, err := writeSkill(tmp, s, nil, readOnlyMode, 0o555)
		if err == nil {
			err = os.Rename(sub, filepath.Join(tmp, s.Name))
		}
		if err != nil {
			_ = makeWritable(tmp)
			_ = os.RemoveAll(tmp)
			return "", err
		}
	}
	if err := os.Chmod(tmp, 0o555); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = makeWritable(tmp)
		_ = os.RemoveAll(tmp)
		return "", err
	}
	return final, nil
}

func copyComplete(dir string, b *Bundle) bool {
	for _, s := range b.Skills {
		if !unedited(filepath.Join(dir, s.Name), s.hashes()) {
			return false
		}
	}
	ents, err := os.ReadDir(dir)
	return err == nil && len(ents) == len(b.Skills)
}

// makeWritable gives the owner write access to every dir under p, so a
// read-only copy rysh made can be replaced. It never follows links.
func makeWritable(p string) error {
	return filepath.WalkDir(p, func(q string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(q, 0o755)
		}
		return nil
	})
}

// AutoConfig is what the automatic install needs.
type AutoConfig struct {
	Home, CodexHome string
	RyshDir         string // ~/.rysh: holds skills/<commit> and skills/state.json
	OptedOut        bool
	RyshVersion     string
}

type autoState struct {
	Commit string `json:"skills_commit"`
}

// Auto is the first-run / after-upgrade path. The opt-out is checked before
// anything is written. Otherwise, once per bundle commit, it installs into the
// targets that exist (never creating ~/.claude or ~/.codex) and writes the
// read-only copy; it returns that copy's path (for RYSH_SKILLS_DIR) and what
// it did (nothing when the commit was already handled).
func Auto(b *Bundle, c AutoConfig) (string, []Result, error) {
	if c.OptedOut {
		return "", nil, nil
	}
	if !writesSupported {
		return "", nil, errUnsupported
	}
	if c.RyshDir == "" {
		return "", nil, errors.New("skills: no rysh dir")
	}
	if ok, err := checkDir(c.RyshDir); err != nil {
		return "", nil, fmt.Errorf("skills: %s: %w", c.RyshDir, err)
	} else if !ok {
		if err := os.MkdirAll(c.RyshDir, 0o755); err != nil {
			return "", nil, err
		}
	}
	base := filepath.Join(c.RyshDir, "skills")
	statePath := filepath.Join(base, "state.json")
	var st autoState
	if raw, err := readNoFollow(statePath); err == nil {
		_ = json.Unmarshal(raw, &st)
	}
	dir, err := ReadOnlyCopy(b, base)
	if err != nil {
		return "", nil, err
	}
	if st.Commit == b.Commit {
		return dir, nil, nil
	}
	ts, err := DefaultTargets(c.Home, c.CodexHome)
	if err != nil {
		return dir, nil, err
	}
	rs := Install(b, ts, Options{RyshVersion: c.RyshVersion})
	raw, _ := json.Marshal(autoState{Commit: b.Commit})
	tmp := statePath + ".tmp"
	_ = os.Remove(tmp)
	if f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o644); err == nil {
		_, werr := f.Write(raw)
		cerr := f.Close()
		if werr == nil && cerr == nil {
			_ = os.Rename(tmp, statePath)
		} else {
			_ = os.Remove(tmp)
		}
	}
	return dir, rs, nil
}
