// SPDX-License-Identifier: Apache-2.0

// Package chatsearch searches what was said in panes: each session's pane
// output (live and past sessions), the Claude/Codex transcripts of the panes
// rysh knows, and the shell history (E7-SRCH, out/e7-srch-design.md).
//
// Every snippet is redacted (SecretNAT detectors + the session's known
// secrets) before it leaves this package, and a query that itself looks like
// a secret is refused.
package chatsearch

import (
	"context"
	"errors"
	"time"
)

// Source names where a hit came from.
type Source string

const (
	SourcePane       Source = "pane"       // the pane's output snapshot
	SourceTranscript Source = "transcript" // a Claude/Codex conversation (user + assistant text)
	SourceHistory    Source = "history"    // the session's shell history
)

// Caps (the design's v1 limits).
const (
	MaxHits         = 200
	MaxSnippetBytes = 400
	Deadline        = 10 * time.Second
)

// Query is one search. Scope is decided by the caller (CLI, ##search, or the
// MCP tool after its policy check); Search does not widen it.
type Query struct {
	Text  string // the literal (case-insensitive) or, with Regex, an RE2 pattern
	Regex bool

	// Sessions limits the search to these session names; empty with
	// AllSessions false means the caller's current session only.
	Sessions    []string
	AllSessions bool
	// PaneID limits the search to one pane ("" = every pane in scope).
	PaneID string

	IncludeTranscripts bool // S-2 sources
}

// Hit is one match. Snippet is already redacted.
type Hit struct {
	Session string    `json:"session"`
	PaneID  string    `json:"pane_id,omitempty"`
	Source  Source    `json:"source"`
	When    time.Time `json:"when,omitempty"` // zero when the source has no time
	Snippet string    `json:"snippet"`
}

// Result is what Search returns.
type Result struct {
	Hits      []Hit `json:"hits"`
	Truncated bool  `json:"truncated"` // a cap (hits, deadline) was reached
	Scanned   int   `json:"scanned"`   // panes + transcripts + histories read
}

// ErrSecretQuery is returned for a query that matches a secret detector (R-2).
var ErrSecretQuery = errors.New("chatsearch: the query looks like a secret; search for nearby words instead")

// Search runs q. Implemented in search.go.
func Search(ctx context.Context, env Env, q Query) (Result, error) {
	return search(ctx, env, q)
}

// Text is one searchable document: a pane's output, a transcript's turns
// flattened to lines, or a shell history.
type Text struct {
	PaneID string
	When   time.Time
	Body   string
}

// Env gives Search its sources; the daemon wires the real ones, tests fake
// them. A nil func means that source is absent.
type Env struct {
	// CurrentSession is the caller's session (the default scope).
	CurrentSession string
	// Sessions lists every session name (live and past) for AllSessions.
	Sessions func(ctx context.Context) ([]string, error)
	// Panes returns each pane's output snapshot in session (never .private).
	Panes func(ctx context.Context, session string) ([]Text, error)
	// Transcripts returns the user + assistant text of session's agent panes.
	Transcripts func(ctx context.Context, session string) ([]Text, error)
	// History returns the session's shell history.
	History func(ctx context.Context, session string) (Text, error)
	// KnownSecrets returns the session's ##secret values for redaction.
	KnownSecrets func(session string) []string
}
