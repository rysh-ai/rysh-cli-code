// SPDX-License-Identifier: Apache-2.0

package skills

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/memory"
)

// SKILLS-CMD a (design 148, security-lead 16157 C-3/C-4): ##skills new writes
// a draft SKILL.md from a pane's last user turns into the project's
// .claude/skills only. A line that looks like it carries a credential is
// withheld whole, never rewritten; the draft never overwrites, never follows
// a link and never has an exec bit. No LLM call: the output is byte for byte.

// DraftInput is everything a draft is made from. Known holds the session's
// registered secret values; they are compared in-process and never written.
type DraftInput struct {
	Name       string
	FromPane   string
	SourceKind string   // "claude", "codex" or "history"
	Turns      []string // the user turns, oldest first, already the last N
	Commands   []string // shell commands the pane ran
	Known      []string
	// Redact replaces registered secrets and SecretNAT matches with markers
	// (the caller passes tools.RedactSecrets bound to Known); nil = identity.
	Redact func(string) string
	Now    time.Time
}

// DraftMarker is .rysh-draft: counts only, never a value.
type DraftMarker struct {
	MadeBy     string `json:"made_by"`
	FromPane   string `json:"from_pane"`
	SourceKind string `json:"source_kind"`
	Turns      int    `json:"turns"`
	MadeAt     string `json:"made_at"`
	Redacted   int    `json:"redacted"`
	Withheld   int    `json:"withheld"`
}

// DraftResult is where the draft went and what was kept out of it.
type DraftResult struct {
	Dir                string
	Redacted, Withheld int
}

// draftMadeBy is the marker's made_by.
const draftMadeBy = "##skills new"

// withheldLine stands in for a line the draft keeps out. It names no rule:
// even the rule can hint at what was there.
const withheldLine = "[line withheld: it looked like a credential]"

var (
	rePEMBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	rePEMEnd   = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	// C-3 shapes memory.CredentialShaped may not flag for a short value:
	// a sensitive assignment, an Authorization header, user:pass@ in a URL.
	reDraftAssign = regexp.MustCompile(`(?i)\b[A-Za-z0-9_.-]*(password|passwd|passphrase|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential|auth)[A-Za-z0-9_.-]*\s*[:=]\s*\S`)
	reDraftAuth   = regexp.MustCompile(`(?i)\bauthorization\s*:|\bbearer\s+\S`)
	reDraftURL    = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s/@:]+:[^\s/@]+@`)
)

// filter is one pass over a text's lines: a flagged line is withheld, a
// private-key block is withheld whole, and kept lines go through redact.
type filter struct {
	known              []string
	redact             func(string) string
	redacted, withheld int
	inKey              bool
}

func (f *filter) line(s string) string {
	switch {
	case f.inKey:
		f.withheld++
		if rePEMEnd.MatchString(s) {
			f.inKey = false
		}
		return withheldLine
	case rePEMBegin.MatchString(s):
		f.withheld++
		f.inKey = !rePEMEnd.MatchString(s)
		return withheldLine
	}
	if _, bad := memory.CredentialShaped(s, f.known); bad ||
		reDraftAssign.MatchString(s) || reDraftAuth.MatchString(s) || reDraftURL.MatchString(s) {
		f.withheld++
		return withheldLine
	}
	if f.redact != nil {
		if r := f.redact(s); r != s {
			f.redacted++
			return r
		}
	}
	return s
}

func (f *filter) text(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		out = append(out, f.line(l))
	}
	return out
}

// WriteDraft writes <cwd>/.claude/skills/<name>/SKILL.md and .rysh-draft.
func WriteDraft(cwd string, in DraftInput) (DraftResult, error) {
	if !ValidName(in.Name) {
		return DraftResult{}, fmt.Errorf("skills new: %q is not a skill name (a-z, 0-9 and -, at most 64)", in.Name)
	}
	if !CleanAbs(cwd) {
		return DraftResult{}, fmt.Errorf("skills new: the pane's cwd %q is not a clean absolute path", cwd)
	}
	if !writesSupported {
		return DraftResult{}, errUnsupported
	}

	f := &filter{known: in.Known, redact: in.Redact}
	body := renderDraft(in, f)

	// Every part below cwd is a real dir, made if missing, never a link.
	parent := cwd
	for _, part := range []string{".claude", "skills"} {
		parent = filepath.Join(parent, part)
		ok, err := checkDir(parent)
		if errors.Is(err, errSymlink) {
			return DraftResult{}, fmt.Errorf("skills new: %s is a link; nothing was written", parent)
		}
		if err != nil {
			return DraftResult{}, fmt.Errorf("skills new: %w", err)
		}
		if ok {
			continue
		}
		if err := os.Mkdir(parent, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return DraftResult{}, fmt.Errorf("skills new: %w", err)
		}
		if ok, err := checkDir(parent); !ok || err != nil {
			return DraftResult{}, fmt.Errorf("skills new: %s is not a real dir; nothing was written", parent)
		}
	}

	dir := filepath.Join(parent, in.Name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return DraftResult{}, fmt.Errorf("skills new: %s already exists; nothing was written (pick another name)", dir)
		}
		return DraftResult{}, fmt.Errorf("skills new: %w", err)
	}

	marker, err := json.MarshalIndent(DraftMarker{
		MadeBy:     draftMadeBy,
		FromPane:   in.FromPane,
		SourceKind: in.SourceKind,
		Turns:      len(in.Turns),
		MadeAt:     in.Now.UTC().Format(time.RFC3339),
		Redacted:   f.redacted,
		Withheld:   f.withheld,
	}, "", "  ")
	if err == nil {
		err = writeExclusive(filepath.Join(dir, skillFileName), []byte(body))
	}
	if err == nil {
		err = writeExclusive(filepath.Join(dir, DraftMarkerName), append(marker, '\n'))
	}
	if err != nil {
		// The dir is ours (exclusive mkdir): take back what was written.
		_ = os.Remove(filepath.Join(dir, skillFileName))
		_ = os.Remove(filepath.Join(dir, DraftMarkerName))
		_ = os.Remove(dir)
		return DraftResult{}, fmt.Errorf("skills new: %w", err)
	}
	return DraftResult{Dir: dir, Redacted: f.redacted, Withheld: f.withheld}, nil
}

// writeExclusive creates p (never over a file, never through a link) 0644.
func writeExclusive(p string, b []byte) error {
	fh, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o644)
	if err != nil {
		return err
	}
	if err := fh.Chmod(0o644); err != nil {
		fh.Close()
		return err
	}
	if _, err := fh.Write(b); err != nil {
		fh.Close()
		return err
	}
	return fh.Close()
}

// renderDraft is the SKILL.md text. disable-model-invocation keeps the agent
// from picking a draft on its own.
func renderDraft(in DraftInput, f *filter) string {
	var b strings.Builder
	fmt.Fprintf(&b, "---\nname: %s\n", in.Name)
	b.WriteString("description: \"TODO - say when to use this skill\"\n")
	b.WriteString("disable-model-invocation: true\n---\n\n")
	fmt.Fprintf(&b, "# %s\n\n", in.Name)
	fmt.Fprintf(&b, "Draft made by %s from pane %s (%s, %d turns). Read every step before you use it.\n",
		draftMadeBy, in.FromPane, in.SourceKind, len(in.Turns))
	if len(in.Turns) > 0 {
		b.WriteString("\n## Steps\n\n")
		for i, t := range in.Turns {
			for j, l := range f.text(t) {
				if j == 0 {
					fmt.Fprintf(&b, "%d. %s\n", i+1, l)
				} else {
					fmt.Fprintf(&b, "   %s\n", l)
				}
			}
		}
	}
	if len(in.Commands) > 0 {
		b.WriteString("\n## Commands run\n\n```sh\n")
		for _, c := range in.Commands {
			for _, l := range f.text(c) {
				b.WriteString(l + "\n")
			}
		}
		b.WriteString("```\n")
	}
	return b.String()
}
