// SPDX-License-Identifier: Apache-2.0

package skills

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// SKILLS-CMD a (design 148): Scan lists the skills each agent pane can use,
// read only. It never follows a link out of a base and reads only the
// front-matter name and description of each SKILL.md.

// Sources of a scanned skill.
const (
	SourceBundled = "bundled" // .rysh-managed with managed_by rysh
	SourceUser    = "user"    // the agent's home skills dir, no marker
	SourceProject = "project" // <agent.cwd>/.claude/skills of a claude pane
	SourceDraft   = "draft"   // has DraftMarkerName (made by ##skills new)
)

// DraftMarkerName marks a skill dir ##skills new wrote.
const DraftMarkerName = ".rysh-draft"

// skillFileName is the file that makes a dir a skill.
const skillFileName = "SKILL.md"

// maxSkillHead is how much of a SKILL.md Scan reads for its front matter.
const maxSkillHead = 64 << 10

// PaneInfo is what Scan needs of a pane: its id, agent kind and cwd.
type PaneInfo struct {
	ID, Kind, Cwd string
}

// ScanInput is the agents' home targets and the session's panes.
type ScanInput struct {
	Targets []Target
	Panes   []PaneInfo
}

// Entry is one skill one agent can use. It never carries file contents
// beyond the front-matter description.
type Entry struct {
	Name, Agent, Source, Path, Description, State string
	// Panes are the panes whose agent sees this skill.
	Panes []string
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidName is the skill name rule: ^[a-z0-9][a-z0-9-]{0,63}$.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// CleanAbs is true for a path that is absolute and already Clean (C-5): an
// agent.cwd that is not is never read.
func CleanAbs(p string) bool { return p != "" && filepath.IsAbs(p) && filepath.Clean(p) == p }

// Scan lists the skills in each target and in each claude pane's project
// dir, sorted by name, agent and source.
func Scan(in ScanInput) []Entry {
	var out []Entry
	userDirs := map[string]bool{}
	for _, t := range in.Targets {
		var panes []string
		for _, p := range in.Panes {
			if p.Kind == t.Name {
				panes = append(panes, p.ID)
			}
		}
		if real, err := filepath.EvalSymlinks(t.Dir); err == nil {
			userDirs[real] = true
		}
		if !targetReadable(t) {
			continue
		}
		for _, e := range scanDir(t.Dir, t.Name, SourceUser) {
			e.Panes = panes
			out = append(out, e)
		}
	}

	// Project skills: one entry per dir, with every claude pane whose cwd
	// holds it. A cwd whose .claude/skills is the user dir adds nothing.
	byPath := map[string]int{}
	for _, p := range in.Panes {
		if p.Kind != "claude" || !CleanAbs(p.Cwd) {
			continue
		}
		dir, ok := projectSkillsDir(p.Cwd)
		if !ok {
			continue
		}
		if real, err := filepath.EvalSymlinks(dir); err == nil && userDirs[real] {
			continue
		}
		for _, e := range scanDir(dir, "claude", SourceProject) {
			if i, seen := byPath[e.Path]; seen {
				out[i].Panes = append(out[i].Panes, p.ID)
				continue
			}
			e.Panes = []string{p.ID}
			byPath[e.Path] = len(out)
			out = append(out, e)
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Agent != b.Agent {
			return a.Agent < b.Agent
		}
		return a.Source < b.Source
	})
	return out
}

// targetReadable is true when Root and Dir are real dirs inside base.
func targetReadable(t Target) bool {
	for _, p := range []string{t.Root, t.Dir} {
		rel, err := filepath.Rel(t.base, p)
		if err != nil || strings.HasPrefix(rel, "..") {
			return false
		}
		if ok, err := checkDir(p); !ok || err != nil {
			return false
		}
	}
	return true
}

// projectSkillsDir is <cwd>/.claude/skills when both parts are real dirs.
func projectSkillsDir(cwd string) (string, bool) {
	claude := filepath.Join(cwd, ".claude")
	dir := filepath.Join(claude, "skills")
	for _, p := range []string{claude, dir} {
		if ok, err := checkDir(p); !ok || err != nil {
			return "", false
		}
	}
	return dir, true
}

// scanDir lists the skill dirs directly in dir: real dirs with a valid name
// and a regular SKILL.md. A link at any level is skipped.
func scanDir(dir, agent, source string) []Entry {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Entry
	for _, de := range des {
		name := de.Name()
		if !ValidName(name) {
			continue
		}
		sd := filepath.Join(dir, name)
		if ok, err := checkDir(sd); !ok || err != nil {
			continue
		}
		sf := filepath.Join(sd, skillFileName)
		info, err := os.Lstat(sf)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		e := Entry{Name: name, Agent: agent, Source: source, Path: sd}
		if head, err := readHeadNoFollow(sf, maxSkillHead); err == nil {
			_, e.Description = frontMatter(head)
		}
		switch ds, _, clean, _ := inspect(sd); {
		case ds == dsMarked:
			e.Source = SourceBundled
			e.State = StateCurrent
			if !clean {
				e.State = StateModified
			}
		case isRegular(filepath.Join(sd, DraftMarkerName)):
			e.Source = SourceDraft
		}
		out = append(out, e)
	}
	return out
}

func isRegular(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode().IsRegular()
}

// readHeadNoFollow reads at most n bytes of p, refusing a link.
func readHeadNoFollow(p string, n int64) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return io.ReadAll(io.LimitReader(f, n))
}

// frontMatter returns the name and description keys of a leading
// "---" block, unquoted; ("", "") when there is none.
func frontMatter(b []byte) (name, desc string) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 4096), maxSkillHead)
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "---" {
		return "", ""
	}
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "---" {
			return name, desc
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok || strings.HasPrefix(k, " ") {
			continue
		}
		switch strings.TrimSpace(k) {
		case "name":
			name = unquote(strings.TrimSpace(v))
		case "description":
			desc = unquote(strings.TrimSpace(v))
		}
	}
	return "", "" // no closing ---: not front matter
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}

// maxSkillShow bounds what ##skills show prints of a SKILL.md.
const maxSkillShow = 256 << 10

// ReadSkillFile reads dir/SKILL.md for ##skills show: a real dir, a regular
// file, never through a link, at most 256 KiB.
func ReadSkillFile(dir string) ([]byte, error) {
	if ok, err := checkDir(dir); !ok || err != nil {
		return nil, errors.New("the skill dir is not a real dir")
	}
	return readHeadNoFollow(filepath.Join(dir, skillFileName), maxSkillShow)
}
