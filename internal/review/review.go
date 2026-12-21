// SPDX-License-Identifier: Apache-2.0

// Package review is the daemon half of diff review (five-sprint plan S1 row
// G3a): what an agent pane changed in its worktree against its base, page by
// page, and line comments a reviewer attaches to it. The desktop app's
// read-only panel is the first reader (.rysh/reports/desktop.md, "G3a: what
// the desktop read-only diff panel needs"); G3b adds sending comments to the
// agent, behind its own review.
//
// Everything here READS. git runs so that it cannot change the repository —
// not even its own index stat cache (GIT_OPTIONAL_LOCKS=0) — and cannot be
// made to run a program the repository configures (--no-ext-diff,
// --no-textconv). It gets a minimal environment, so no credential reaches it.
// Only paths in the change list are ever diffed, gitignored files are never
// listed, and every path is repo-relative.
package review

import (
	"errors"
	"time"
)

// Errors carry the reply codes the panel switches on.
var (
	ErrNotARepo        = errors.New("not_a_repo")
	ErrPathOutsideRepo = errors.New("path_outside_repo")
	ErrNotInDiff       = errors.New("path_not_in_diff")
	ErrTooLarge        = errors.New("too_large")
	ErrStale           = errors.New("stale")
	ErrBadBase         = errors.New("bad_base")
	ErrPaneGone        = errors.New("pane_gone")
	ErrNoWorktree      = errors.New("no_worktree")
)

// Code is the reply code for err ("" for nil, "error" for anything else).
func Code(err error) string {
	for _, e := range []error{ErrNotARepo, ErrPathOutsideRepo, ErrNotInDiff, ErrTooLarge, ErrStale, ErrBadBase, ErrPaneGone, ErrNoWorktree, ErrNoPR, ErrNoToken, ErrGitHub, ErrGateClosed, ErrMaxTries, ErrNoCheck} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	if err == nil {
		return ""
	}
	return "error"
}

// Base is what a diff is taken against.
type Base struct {
	Ref    string `json:"ref"`    // what was asked for or found (e.g. origin/dev); "HEAD" for the fallback
	Source string `json:"source"` // flag | meta | upstream | origin-head | head
	SHA    string `json:"sha"`    // the merge-base of HEAD and Ref: where the diff starts
}

// Head is the working tree's state.
type Head struct {
	SHA   string `json:"sha"`
	Dirty bool   `json:"dirty"` // uncommitted or untracked changes
}

// FileEntry is one changed file in the list.
type FileEntry struct {
	Path      string `json:"path"`
	OldPath   string `json:"old_path,omitempty"`
	Status    string `json:"status"` // A | M | D | R
	Untracked bool   `json:"untracked,omitempty"`
	Binary    bool   `json:"binary"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

// FileList is diff_files: the changed files of a worktree against its base.
type FileList struct {
	Repo      string      `json:"repo"` // display name, never an absolute path
	Dir       string      `json:"-"`
	Base      Base        `json:"base"`
	Head      Head        `json:"head"`
	Token     string      `json:"token"` // changes whenever the diff does; diff_file answers stale on a mismatch
	Files     []FileEntry `json:"files"`
	Truncated bool        `json:"truncated"`
	Omitted   int         `json:"omitted,omitempty"`
	// DirSource names where the pane's directory came from (review.dir,
	// agent.cwd, fleet.worktree, shell, startup): the first three are pane
	// meta the agent can set, so the reviewer is shown which one was used.
	DirSource string `json:"dir_source,omitempty"`
}

// Line is one line of a hunk. K is ' ', '+' or '-'; O and N are the old and
// new line numbers (0 = none); T is the text, safe to render as text.
type Line struct {
	K string `json:"k"`
	O int    `json:"o,omitempty"`
	N int    `json:"n,omitempty"`
	T string `json:"t"`
}

// Hunk is one @@ block.
type Hunk struct {
	Header   string `json:"header"`
	OldStart int    `json:"old_start"`
	OldLines int    `json:"old_lines"`
	NewStart int    `json:"new_start"`
	NewLines int    `json:"new_lines"`
	Lines    []Line `json:"lines"`
}

// FileDiff is diff_file: one file's hunks, one page at a time.
type FileDiff struct {
	Path       string `json:"path"`
	Binary     bool   `json:"binary"`
	TooLarge   bool   `json:"too_large"`
	Hunks      []Hunk `json:"hunks"`
	NextCursor int    `json:"next_cursor,omitempty"` // index of the next hunk; 0 = no more
	Token      string `json:"token"`
}

// Limits bound what a diff may return.
type Limits struct {
	MaxFiles     int // files listed; the rest are counted in Omitted
	MaxFileBytes int // a file's patch above this is too_large
	PageLines    int // lines per diff_file page (whole hunks)
}

// DefaultLimits are the panel's: ~500 files, 1 MB a file, ~2000 lines a page.
var DefaultLimits = Limits{MaxFiles: 500, MaxFileBytes: 1 << 20, PageLines: 2000}

// Author of a comment.
type Author struct {
	Kind string `json:"kind"` // user | agent
	Name string `json:"name"`
}

// Comment is one reviewer note on a line (or lines) of the diff.
type Comment struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	Side      string `json:"side"` // old | new
	Line      int    `json:"line"`
	EndLine   int    `json:"end_line,omitempty"`
	Body      string `json:"body"`
	Author    Author `json:"author"`
	CreatedAt int64  `json:"created_at"` // unix ms
	State     string `json:"state"`      // open | resolved | sent
	AnchorSHA string `json:"anchor_sha"` // HEAD when the comment was made
	FileHash  string `json:"file_hash,omitempty"`
	Outdated  bool   `json:"outdated"` // the file changed since the comment (computed on read)
	// Provenance the daemon recorded (second-reader review 1): the door a
	// write came through and who changed the state. Pane identity inside a
	// session is self-asserted (rysh exec --pane-id), so this is a record
	// for the human, not an authentication.
	Via     string `json:"via,omitempty"`
	StateBy string `json:"state_by,omitempty"`
	StateAt int64  `json:"state_at,omitempty"`
	SentAt  int64  `json:"sent_at,omitempty"` // unix ms when it was sent to the agent (state "sent")
	// Blocking marks a merge-blocking todo (SC-C2): a merge is refused while
	// one is not resolved. A todo may name no path or line (the whole change).
	Blocking bool `json:"blocking"`
}

// Comment limits.
const (
	MaxComments    = 500
	MaxCommentBody = 8000
	MaxPathLen     = 4096
)

func nowMS() int64 { return time.Now().UnixMilli() }
