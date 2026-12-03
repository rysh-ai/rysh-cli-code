// SPDX-License-Identifier: Apache-2.0

package boatmove

// FL-1 (rr-order-211; design root out/fl-1-design.md, security-lead ledger
// 426 M-1..M-4): plan moving every pane of a tab into ONE sandbox. Each
// distinct worktree is one root, planned by BP's rules (the same refused
// list, M-1); a transcript goes only for a pane the user picked (M-2); one
// digest covers every root, pane and pick, and the seed totals are for the
// whole fleet (M-3); the layout doc names no owner, member or share (M-4).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
)

// MaxFleetPanes is the most panes one fleet move takes: what the sized
// sandbox (SZ-1, 2 vCPU / 4 GiB) holds.
const MaxFleetPanes = 8

// MaxLayoutBytes caps the layout doc sent with the batch agent start (the
// server's cap, boat-api (c)).
const MaxLayoutBytes = 16 << 10

// maxLayoutString caps each string of the layout doc (a title, a lane).
const maxLayoutString = 256

// fleetMetaKeys are the only fleet meta keys the layout doc carries; it
// names them without the "fleet." prefix, as boat-api's layout parse does.
var fleetMetaKeys = []string{"fleet.role", "fleet.unit"}

var paneKeyRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// boat-api takes a pane directory of these characters only, and an agent
// directory of at most maxAgentCwd bytes under sandboxWorkDir, where the seed
// unpacks.
var paneCwdRe = regexp.MustCompile(`^[A-Za-z0-9._/-]*$`)

const (
	sandboxWorkDir = "/home/rysh/work"
	maxAgentCwd    = 512
)

// FleetPaneIn is one pane of the tab, as the daemon knows it.
type FleetPaneIn struct {
	Key, Title, Kind, SessionID, Cwd, Lane string
	Fleet                                  map[string]string
}

// FleetPane is one pane of a fleet plan.
type FleetPane struct {
	Key, Title, Kind, SessionID, Lane string
	// Index is the pane's place in the tab; Root its worktree in Roots;
	// CwdRel its directory inside that root.
	Index, Root int
	CwdRel      string
	Fleet       map[string]string
	// Transcript is set only for a picked agent pane; it goes into its
	// root's seed at TranscriptInSeed.
	Transcript      string
	TranscriptBytes int64
}

// FleetRoot is one worktree a fleet move seeds.
type FleetRoot struct {
	Dir     string
	Files   []string
	Bytes   int64
	Refused []string
}

// Fleet is what a fleet move would send.
type Fleet struct {
	Tab    string
	Roots  []FleetRoot
	Panes  []FleetPane
	digest string
}

// BuildFleet plans a fleet move. picks names the panes whose session
// transcript goes (by key, or "all" for every agent pane); every other agent
// starts a new session in the sandbox.
func BuildFleet(tab string, panes []FleetPaneIn, picks []string, claudeProjects string) (Fleet, error) {
	switch {
	case len(panes) == 0:
		return Fleet{}, errors.New("the tab has no panes to move")
	case len(panes) > MaxFleetPanes:
		return Fleet{}, fmt.Errorf("the tab has %d panes; a fleet move takes at most %d panes", len(panes), MaxFleetPanes)
	}
	f := Fleet{Tab: clip(tab)}
	keys := map[string]bool{}
	agents := map[string]bool{}
	sessions := map[string]string{} // session id -> pane key
	roots := map[string]int{}
	for i, in := range panes {
		if !paneKeyRe.MatchString(in.Key) || keys[in.Key] {
			return Fleet{}, fmt.Errorf("pane %q: not a valid pane key, or named twice", in.Key)
		}
		keys[in.Key] = true
		switch in.Kind {
		case "claude":
			if !sessionIDRe.MatchString(in.SessionID) {
				return Fleet{}, fmt.Errorf("pane %s: its session id is not a valid id", in.Key)
			}
			// FL1-6: one session resumed twice would race on one transcript.
			if other, dup := sessions[strings.ToLower(in.SessionID)]; dup {
				return Fleet{}, fmt.Errorf("pane %s runs the same session as pane %s; close one of them first", in.Key, other)
			}
			sessions[strings.ToLower(in.SessionID)] = in.Key
			agents[in.Key] = true
		case "shell":
		default:
			// codex keeps its sessions elsewhere; it joins when its store is known.
			return Fleet{}, fmt.Errorf("pane %s runs %q, which cannot move yet; close it or move the other panes on their own", in.Key, in.Kind)
		}
		// FL1-5: an unreadable directory comes as ""; filepath.Abs would make
		// that the daemon's own directory and seed an unrelated repository.
		if strings.TrimSpace(in.Cwd) == "" {
			return Fleet{}, fmt.Errorf("pane %s: its directory could not be read, so it cannot move", in.Key)
		}
		top, rel, err := worktreeOf(in.Cwd)
		if err != nil {
			return Fleet{}, fmt.Errorf("pane %s: %w", in.Key, err)
		}
		r, ok := roots[top]
		if !ok {
			files, refused, n, err := listTree(top)
			if err != nil {
				return Fleet{}, fmt.Errorf("pane %s: %w", in.Key, err)
			}
			r = len(f.Roots)
			roots[top] = r
			f.Roots = append(f.Roots, FleetRoot{Dir: top, Files: files, Bytes: n, Refused: refused})
		}
		// Refused here rather than by the server after the seed is sent.
		if !paneCwdRe.MatchString(rel) {
			return Fleet{}, fmt.Errorf("pane %s: its directory %q has a character a sandbox cannot use (letters, digits, . _ - and / only); move it from a plainly named directory", in.Key, rel)
		}
		if n := len(path.Join(sandboxWorkDir, f.RootName(r), rel)); n > maxAgentCwd {
			return Fleet{}, fmt.Errorf("pane %s: its directory is %d bytes deep in the sandbox, more than %d", in.Key, n, maxAgentCwd)
		}
		p := FleetPane{Key: in.Key, Title: clip(in.Title), Kind: in.Kind, Lane: clip(in.Lane), Index: i, Root: r, CwdRel: rel, Fleet: map[string]string{}}
		if in.Kind == "claude" {
			p.SessionID = in.SessionID
		}
		for _, k := range fleetMetaKeys {
			if v := strings.TrimSpace(in.Fleet[k]); v != "" {
				p.Fleet[strings.TrimPrefix(k, "fleet.")] = clip(v)
			}
		}
		f.Panes = append(f.Panes, p)
	}
	picked := map[string]bool{}
	for _, k := range picks {
		switch {
		case k == "all":
			for a := range agents {
				picked[a] = true
			}
		case !keys[k]:
			return Fleet{}, fmt.Errorf("--with-transcript names %q, which is not a pane of this tab", k)
		case !agents[k]:
			return Fleet{}, fmt.Errorf("--with-transcript names %q, which runs no agent session", k)
		default:
			picked[k] = true
		}
	}
	for i := range f.Panes {
		p := &f.Panes[i]
		if !picked[p.Key] {
			continue
		}
		var err error
		if p.Transcript, p.TranscriptBytes, err = findTranscript(claudeProjects, p.SessionID); err != nil {
			return Fleet{}, fmt.Errorf("pane %s: %w", p.Key, err)
		}
	}
	// The seed totals are the server's for one sandbox: every root and every
	// transcript together.
	if err := checkTotals(f.Bytes(), f.Entries(), "this fleet"); err != nil {
		return Fleet{}, err
	}
	if _, err := f.Layout(); err != nil {
		return Fleet{}, err
	}
	f.digest = f.computeDigest()
	return f, nil
}

// worktreeOf resolves a pane's directory to its git top-level and the
// directory inside it.
func worktreeOf(cwd string) (top, rel string, err error) {
	abs, err := filepath.Abs(cwd)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		return "", "", fmt.Errorf("its directory cannot be read: %w", err)
	}
	// safegit (GT-1): the repository's own config runs nothing here.
	cmd := safegit.Command(context.Background(), "-C", abs, "rev-parse", "--show-toplevel")
	cmd.Env = safegit.Environ(append(os.Environ(), "GIT_OPTIONAL_LOCKS=0"))
	out, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("%s is not in a git repository (a move sends the repository's files)", abs)
	}
	if top, err = filepath.EvalSymlinks(strings.TrimSpace(string(out))); err != nil {
		return "", "", err
	}
	if rel, err = filepath.Rel(top, abs); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("%s is outside its repository", abs)
	}
	if err := refuseTop(top); err != nil {
		return "", "", err
	}
	if rel == "." {
		rel = ""
	}
	return top, filepath.ToSlash(rel), nil
}

// refuseTop refuses a repository whose top is the home directory or the
// filesystem root (security-lead ledger 426 DM-1).
func refuseTop(top string) error {
	if filepath.Clean(top) == string(filepath.Separator) {
		return errors.New("the repository is the whole filesystem (its top is /); move from a project repository")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if h, err := filepath.EvalSymlinks(home); err == nil {
			home = h
		}
		if filepath.Clean(top) == filepath.Clean(home) {
			return errors.New("the repository is your home directory (its top is $HOME, e.g. a dotfiles repository); move from a project repository")
		}
	}
	return nil
}

// clip bounds a layout string, on a rune boundary.
func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLayoutString {
		return s
	}
	s = s[:maxLayoutString]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// Bytes is every byte the fleet sends: the roots' files and the transcripts.
func (f Fleet) Bytes() int64 {
	var n int64
	for _, r := range f.Roots {
		n += r.Bytes
	}
	for _, p := range f.Panes {
		n += p.TranscriptBytes
	}
	return n
}

// Entries is every file the fleet sends, transcripts included.
func (f Fleet) Entries() int {
	n := 0
	for _, r := range f.Roots {
		n += len(r.Files)
	}
	for _, p := range f.Panes {
		if p.Transcript != "" {
			n++
		}
	}
	return n
}

// Digest identifies exactly what this fleet sends: every root's files (as
// Plan.Digest), every pane's place and kind, the picks and their transcripts.
// A move runs only with the digest the user was shown.
func (f Fleet) Digest() string { return f.digest }

// Changed reports whether a file or a picked transcript of the fleet changed
// since it was built.
func (f Fleet) Changed() bool { return f.computeDigest() != f.digest }

func (f Fleet) computeDigest() string {
	h := sha256.New()
	fmt.Fprintf(h, "tab\x00%s\x00", f.Tab)
	for i, r := range f.Roots {
		fmt.Fprintf(h, "root\x00%d\x00%s\x00", i, r.Dir)
		for _, file := range r.Files {
			hashStat(h, file, filepath.Join(r.Dir, filepath.FromSlash(file)))
		}
	}
	doc, _ := f.Layout()
	h.Write(doc)
	for _, p := range f.Panes {
		fmt.Fprintf(h, "pane\x00%s\x00%s\x00", p.Key, p.SessionID)
		if p.Transcript != "" {
			hashStat(h, TranscriptInSeed(p.SessionID), p.Transcript)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// RootName is where root i is unpacked under the sandbox's work directory.
func (f Fleet) RootName(i int) string {
	base := strings.Map(func(r rune) rune {
		if r < 0x80 && (r == '-' || r == '_' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return r
		}
		return '_'
	}, filepath.Base(f.Roots[i].Dir))
	return fmt.Sprintf("%d-%s", i+1, clip(strings.TrimLeft(base, ".")))
}

// Preview is what the user is shown before consenting: each root's files (up
// to previewCap) and each refusal under its root (FL1-1), what each pane
// becomes, each picked transcript with its size and what it can hold (FL1-2),
// and the fleet digest --yes must repeat. Never any content.
func (f Fleet) Preview() []string {
	var lines []string
	for i, r := range f.Roots {
		lines = append(lines, fmt.Sprintf("root %s from %s: %d files, %s (git-tracked + untracked not ignored; .git is not sent)", f.RootName(i), r.Dir, len(r.Files), size(r.Bytes)))
		for j, file := range r.Files {
			if j == previewCap {
				lines = append(lines, fmt.Sprintf("  … and %d more", len(r.Files)-previewCap))
				break
			}
			lines = append(lines, "  "+file)
		}
		if len(r.Refused) > 0 {
			lines = append(lines, fmt.Sprintf("  not sent from %s (%d):", f.RootName(i), len(r.Refused)))
			for _, x := range r.Refused {
				lines = append(lines, "    "+x)
			}
		}
	}
	for _, p := range f.Panes {
		at := f.RootName(p.Root)
		if p.CwdRel != "" {
			at += "/" + p.CwdRel
		}
		switch {
		case p.Kind == "shell":
			lines = append(lines, fmt.Sprintf("pane %s (%s): a shell, re-created empty in %s (no scrollback, nothing running)", p.Key, p.Title, at))
		case p.Transcript != "":
			lines = append(lines, fmt.Sprintf("pane %s (%s): %s resumes its session in %s; its WHOLE transcript goes (%d bytes): it can hold anything pasted into that session, file contents and command output included", p.Key, p.Title, p.Kind, at, p.TranscriptBytes))
		default:
			lines = append(lines, fmt.Sprintf("pane %s (%s): %s starts a NEW session in %s (no transcript sent; pick it with --with-transcript=%s)", p.Key, p.Title, p.Kind, at, p.Key))
		}
	}
	lines = append(lines, fmt.Sprintf("total %s in %d files; fleet plan %s", size(f.Bytes()), f.Entries(), f.Digest()))
	return lines
}

// layoutPane is one pane of the layout doc. The doc is the only free-form
// thing the batch start carries: bounded, no argv, no env, no owner.
type layoutPane struct {
	Key        string            `json:"key"`
	Title      string            `json:"title"`
	Kind       string            `json:"kind"`
	Lane       string            `json:"lane"`
	Index      int               `json:"index"`
	Root       int               `json:"root"`
	Cwd        string            `json:"cwd"`
	Transcript bool              `json:"transcript"`
	Fleet      map[string]string `json:"fleet,omitempty"`
}

type layoutDoc struct {
	Tab   string       `json:"tab"`
	Panes []layoutPane `json:"panes"`
}

// Layout is the bounded layout doc (at most MaxLayoutBytes).
func (f Fleet) Layout() ([]byte, error) {
	d := layoutDoc{Tab: f.Tab}
	for _, p := range f.Panes {
		lp := layoutPane{Key: p.Key, Title: p.Title, Kind: p.Kind, Lane: p.Lane, Index: p.Index, Root: p.Root, Cwd: p.CwdRel, Transcript: p.Transcript != ""}
		if len(p.Fleet) > 0 {
			lp.Fleet = p.Fleet
		}
		d.Panes = append(d.Panes, lp)
	}
	b, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxLayoutBytes {
		return nil, fmt.Errorf("the fleet's layout is %d bytes, more than %d", len(b), MaxLayoutBytes)
	}
	return b, nil
}

// FleetAgent is one agent of the batch start (boat-api (b)): Cwd is under
// its seeded root; SessionID and Transcript are set only for a picked pane.
type FleetAgent struct {
	Key, Kind, Cwd        string
	SessionID, Transcript string
}

// Agents lists the agent panes for the batch start, with workDir the
// sandbox's seed directory. A shell pane is layout only.
func (f Fleet) Agents(workDir string) []FleetAgent {
	var out []FleetAgent
	for _, p := range f.Panes {
		if p.Kind == "shell" {
			continue
		}
		a := FleetAgent{Key: p.Key, Kind: p.Kind, Cwd: path.Join(workDir, f.RootName(p.Root), p.CwdRel)}
		if p.Transcript != "" {
			a.SessionID, a.Transcript = p.SessionID, TranscriptInSeed(p.SessionID)
		}
		out = append(out, a)
	}
	return out
}

// WriteSeed packs the whole fleet into ONE seed (boat-api (a)): each root's
// files under its top-level RootName directory, then the picked transcripts
// at TranscriptInSeed, in parts as Plan.WriteParts.
func (f Fleet) WriteSeed(budget int64, emit func(part int, r io.Reader) error) error {
	var entries []entry
	for i, r := range f.Roots {
		dir := f.RootName(i)
		for _, rel := range r.Files {
			entries = append(entries, entry{rel, filepath.Join(r.Dir, filepath.FromSlash(rel)), dir + "/" + rel})
		}
	}
	for _, p := range f.Panes {
		if p.Transcript != "" {
			entries = append(entries, entry{"", p.Transcript, TranscriptInSeed(p.SessionID)})
		}
	}
	return writeParts(entries, budget, emit)
}
