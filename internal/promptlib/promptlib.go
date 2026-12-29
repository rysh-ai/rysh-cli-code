// SPDX-License-Identifier: Apache-2.0

// Package promptlib is the team prompt library (PROMPT-LIB, root design 150):
// prompts are <name>.md files with a small YAML header (name, version, vars,
// optional agent), found in the repo's .rysh/prompts, then the team dir, then
// rysh's built-in starters. A pinned version that does not match is refused.
package promptlib

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Sources of a prompt, in search order.
const (
	SourceRepo    = "repo"
	SourceTeam    = "team"
	SourceBuiltin = "built-in"
)

// Size caps: a prompt file, and the text rendered from it.
const (
	MaxFile     = 64 << 10
	MaxRendered = 16 << 10
)

// Errors a caller can tell apart.
var (
	ErrBadName    = errors.New("promptlib: not a prompt name (a-z, 0-9 and -, at most 64)")
	ErrNotFound   = errors.New("promptlib: no such prompt")
	ErrVersion    = errors.New("promptlib: pinned version does not match")
	ErrBadFile    = errors.New("promptlib: bad prompt file")
	ErrLink       = errors.New("promptlib: a link in the prompt path")
	ErrTooBig     = errors.New("promptlib: too big")
	ErrMissingVar = errors.New("promptlib: a var has no value")
	ErrUnknownVar = errors.New("promptlib: a value for a var the prompt does not declare")
	ErrControl    = errors.New("promptlib: a control byte in a value")
)

//go:embed builtin/*.md
var builtinFS embed.FS

// Prompt is one loaded prompt.
type Prompt struct {
	Name    string
	Version int
	Vars    []string
	Agent   string
	Body    string
	Source  string
	Path    string
	// ShadowsBuiltin is true for a repo or team prompt with a built-in's name.
	ShadowsBuiltin bool
}

// Lib is where to look: RepoRoot (its .rysh/prompts) and TeamDir. Either may
// be empty; the built-ins are always there.
type Lib struct {
	RepoRoot string
	TeamDir  string
}

var (
	nameRE        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	varRE         = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	agentRE       = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	placeholderRE = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)
)

// ValidName is the prompt name rule: ^[a-z0-9][a-z0-9-]{0,63}$.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// ParseRef splits name[@version]; version 0 means any.
func ParseRef(ref string) (string, int, error) {
	name, ver, pinned := strings.Cut(ref, "@")
	if !ValidName(name) {
		return "", 0, fmt.Errorf("%w: %q", ErrBadName, name)
	}
	if !pinned {
		return name, 0, nil
	}
	v, err := strconv.Atoi(ver)
	if err != nil || v < 1 || strconv.Itoa(v) != ver {
		return "", 0, fmt.Errorf("%w: %q is not a version (a whole number from 1)", ErrBadName, ver)
	}
	return name, v, nil
}

type header struct {
	Name    string   `yaml:"name"`
	Version int      `yaml:"version"`
	Vars    []string `yaml:"vars"`
	Agent   string   `yaml:"agent"`
}

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrBadFile, fmt.Sprintf(format, a...))
}

// Parse reads one prompt file called fileName (without .md).
func Parse(fileName string, raw []byte) (Prompt, error) {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return Prompt{}, bad("%s: no --- header", fileName)
	}
	head, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		if h, found := strings.CutSuffix(rest, "\n---"); found {
			head, body, ok = h, "", true
		}
	}
	if !ok {
		return Prompt{}, bad("%s: the header has no closing ---", fileName)
	}
	var h header
	dec := yaml.NewDecoder(bytes.NewReader([]byte(head)))
	dec.KnownFields(true)
	if err := dec.Decode(&h); err != nil {
		return Prompt{}, bad("%s: header: %v", fileName, err)
	}
	switch {
	case h.Name != fileName:
		return Prompt{}, bad("%s: header name %q is not the file name", fileName, h.Name)
	case h.Version < 1:
		return Prompt{}, bad("%s: version must be a whole number from 1", fileName)
	case h.Agent != "" && !agentRE.MatchString(h.Agent):
		return Prompt{}, bad("%s: agent %q is not an agent kind", fileName, h.Agent)
	case strings.TrimSpace(body) == "":
		return Prompt{}, bad("%s: the prompt is empty", fileName)
	}
	declared := map[string]bool{}
	for _, v := range h.Vars {
		if !varRE.MatchString(v) || declared[v] {
			return Prompt{}, bad("%s: var %q (a-z, 0-9 and _, each once)", fileName, v)
		}
		declared[v] = true
	}
	for _, m := range placeholderRE.FindAllStringSubmatch(body, -1) {
		if !declared[m[1]] {
			return Prompt{}, bad("%s: {{%s}} is not in vars", fileName, m[1])
		}
	}
	return Prompt{Name: h.Name, Version: h.Version, Vars: h.Vars, Agent: h.Agent, Body: body}, nil
}

// Render fills {{var}} from vals.
func (p Prompt) Render(vals map[string]string) (string, error) {
	declared := map[string]bool{}
	for _, v := range p.Vars {
		declared[v] = true
		if _, ok := vals[v]; !ok {
			return "", fmt.Errorf("%w: %s (give %s=<value>)", ErrMissingVar, v, v)
		}
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !declared[k] {
			return "", fmt.Errorf("%w: %s", ErrUnknownVar, k)
		}
		for _, r := range vals[k] {
			if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
				return "", fmt.Errorf("%w: %s", ErrControl, k)
			}
		}
	}
	out := placeholderRE.ReplaceAllStringFunc(p.Body, func(m string) string {
		return vals[placeholderRE.FindStringSubmatch(m)[1]]
	})
	if len(out) > MaxRendered {
		return "", fmt.Errorf("%w: the rendered prompt is over %d bytes", ErrTooBig, MaxRendered)
	}
	return out, nil
}

// OneLine collapses all whitespace to single spaces, so typed text never
// carries its own Enter.
func OneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// place is one directory a prompt can come from.
type place struct {
	source string
	dir    string // "" for the built-ins
	err    error  // set when the directory itself is refused
}

// places are the directories to search, in order. A missing one is left out;
// a refused one (a link where none may be) is kept with its error.
func (l Lib) places() []place {
	var out []place
	if l.RepoRoot != "" {
		dir := l.RepoRoot
		var err error
		present := true
		for _, part := range []string{".rysh", "prompts"} {
			dir = filepath.Join(dir, part)
			info, lerr := os.Lstat(dir)
			if errors.Is(lerr, fs.ErrNotExist) {
				present = false
				break
			}
			switch {
			case lerr != nil:
				err = lerr
			case info.Mode()&fs.ModeSymlink != 0:
				err = fmt.Errorf("%w: %s", ErrLink, dir)
			case !info.IsDir():
				err = bad("%s is not a directory", dir)
			}
			if err != nil {
				break
			}
		}
		if present {
			out = append(out, place{source: SourceRepo, dir: dir, err: err})
		}
	}
	if l.TeamDir != "" {
		// The team dir may be a link (the user's own home); files in it may not.
		if real, err := filepath.EvalSymlinks(l.TeamDir); err == nil {
			if info, err := os.Stat(real); err == nil && info.IsDir() {
				out = append(out, place{source: SourceTeam, dir: real})
			}
		}
	}
	return append(out, place{source: SourceBuiltin})
}

// load reads name from one place; found is false when it has no such file.
func (pl place) load(name string) (p Prompt, found bool, err error) {
	if pl.err != nil {
		return Prompt{}, true, pl.err
	}
	var raw []byte
	path := name + ".md"
	if pl.source == SourceBuiltin {
		raw, err = builtinFS.ReadFile("builtin/" + path)
		if errors.Is(err, fs.ErrNotExist) {
			return Prompt{}, false, nil
		}
	} else {
		path = filepath.Join(pl.dir, path)
		raw, err = readNoFollow(path)
		if errors.Is(err, fs.ErrNotExist) {
			return Prompt{}, false, nil
		}
	}
	if err != nil {
		return Prompt{}, true, err
	}
	p, err = Parse(name, raw)
	if err != nil {
		return Prompt{}, true, err
	}
	p.Source, p.Path = pl.source, path
	return p, true, nil
}

// readNoFollow reads a regular file that is not a link, at most MaxFile
// bytes. The open file must be the one Lstat saw, so a swap in between fails.
func readNoFollow(path string) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if before.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s", ErrLink, path)
	}
	if !before.Mode().IsRegular() {
		return nil, bad("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, after) {
		return nil, fmt.Errorf("%w: %s changed while it was opened", ErrLink, path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxFile+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxFile {
		return nil, fmt.Errorf("%w: %s is over %d bytes", ErrTooBig, path, MaxFile)
	}
	return raw, nil
}

func isBuiltin(name string) bool {
	_, err := fs.Stat(builtinFS, "builtin/"+name+".md")
	return err == nil
}

// Get returns the prompt ref names (name or name@version). The first place
// that has the name answers: an unreadable copy there is an error, never a
// fall-through to a later place.
func (l Lib) Get(ref string) (Prompt, error) {
	name, version, err := ParseRef(ref)
	if err != nil {
		return Prompt{}, err
	}
	for _, pl := range l.places() {
		p, found, err := pl.load(name)
		if !found {
			continue
		}
		if err != nil {
			return Prompt{}, err
		}
		p.ShadowsBuiltin = p.Source != SourceBuiltin && isBuiltin(name)
		if version != 0 && p.Version != version {
			return Prompt{}, fmt.Errorf("%w: %s is version %d (%s), not @%d", ErrVersion, name, p.Version, p.Source, version)
		}
		return p, nil
	}
	return Prompt{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// names lists the prompt names one place holds.
func (pl place) names() ([]string, error) {
	if pl.err != nil {
		return nil, pl.err
	}
	var des []fs.DirEntry
	var err error
	if pl.source == SourceBuiltin {
		des, err = builtinFS.ReadDir("builtin")
	} else {
		des, err = os.ReadDir(pl.dir)
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, de := range des {
		if n, ok := strings.CutSuffix(de.Name(), ".md"); ok && ValidName(n) {
			out = append(out, n)
		}
	}
	return out, nil
}

// List returns the prompt that wins for each name, sorted by name, and the
// files it could not load.
func (l Lib) List() ([]Prompt, []error) {
	var out []Prompt
	var errs []error
	seen := map[string]bool{}
	for _, pl := range l.places() {
		names, err := pl.names()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, n := range names {
			if seen[n] {
				continue
			}
			seen[n] = true
			p, _, err := pl.load(n)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			p.ShadowsBuiltin = p.Source != SourceBuiltin && isBuiltin(n)
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, errs
}
