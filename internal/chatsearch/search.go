// SPDX-License-Identifier: Apache-2.0

package chatsearch

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/memory"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

// scanByteBudget bounds the bytes one Search reads across every source (SR-3).
var scanByteBudget int64 = 32 << 20

// pemWithheld replaces every line of a private-key block before redaction, so
// a block whose END line is missing (a cut snapshot, a history entry) cannot
// leave its body lines to the line-level checks alone.
const pemWithheld = "[line withheld: private-key-block]"

var rePEMBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
var rePEMEnd = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY-----`)

// minKnownQueryLen is the shortest registered value a query is checked
// against (R-2); shorter values would refuse ordinary words.
const minKnownQueryLen = 4

type scanner struct {
	ctx     context.Context
	q       Query
	re      *regexp.Regexp
	known   []string
	res     Result
	budget  int64
	stopped bool
}

func search(ctx context.Context, env Env, q Query) (Result, error) {
	text := strings.TrimSpace(q.Text)
	if text == "" {
		return Result{}, errors.New("chatsearch: empty query")
	}
	sessions, err := scopeSessions(ctx, env, q)
	if err != nil {
		return Result{}, err
	}
	// The redaction uses every in-scope session's registered values: a value
	// registered in one session may well be printed in another.
	known := knownFor(env, sessions)
	if secretQuery(text, known) {
		return Result{}, ErrSecretQuery
	}
	var re *regexp.Regexp
	if q.Regex {
		re, err = regexp.Compile(text) // RE2: linear time
	} else {
		re, err = regexp.Compile("(?i)" + regexp.QuoteMeta(text))
	}
	if err != nil {
		return Result{}, fmt.Errorf("chatsearch: bad pattern: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, Deadline)
	defer cancel()
	s := &scanner{ctx: ctx, q: q, re: re, known: known, budget: scanByteBudget, res: Result{Hits: []Hit{}}}
	for _, sess := range sessions {
		if s.stopped || s.expired() {
			break
		}
		s.session(env, sess)
	}
	return s.res, nil
}

// scopeSessions is the session list Query asks for; Search never widens it.
func scopeSessions(ctx context.Context, env Env, q Query) ([]string, error) {
	var list []string
	switch {
	case q.AllSessions:
		if env.Sessions != nil {
			all, err := env.Sessions(ctx)
			if err != nil {
				return nil, fmt.Errorf("chatsearch: list sessions: %w", err)
			}
			list = append(list, all...)
		}
		if env.CurrentSession != "" {
			list = append([]string{env.CurrentSession}, list...)
		}
	case len(q.Sessions) > 0:
		list = append(list, q.Sessions...)
	default:
		list = []string{env.CurrentSession}
	}
	seen := map[string]bool{}
	out := list[:0:0]
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, errors.New("chatsearch: no session to search")
	}
	return out, nil
}

func knownFor(env Env, sessions []string) []string {
	if env.KnownSecrets == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(vs []string) {
		for _, v := range vs {
			if v != "" && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	if env.CurrentSession != "" {
		add(env.KnownSecrets(env.CurrentSession))
	}
	for _, s := range sessions {
		add(env.KnownSecrets(s))
	}
	return out
}

// secretQuery is R-2: a query that matches a detector, is credential-shaped,
// or holds a registered value is refused, so a search cannot confirm a secret.
func secretQuery(text string, known []string) bool {
	low := strings.ToLower(text)
	for _, k := range known {
		if len(k) >= minKnownQueryLen && strings.Contains(low, strings.ToLower(k)) {
			return true
		}
	}
	if rePEMBegin.MatchString(text) {
		return true
	}
	if _, bad := memory.CredentialShaped(text, known); bad {
		return true
	}
	return tools.RedactSecrets(text, known) != text
}

func (s *scanner) expired() bool {
	if s.ctx.Err() != nil {
		s.res.Truncated = true
		s.stopped = true
		return true
	}
	return false
}

func (s *scanner) session(env Env, sess string) {
	if env.Panes != nil {
		texts, err := env.Panes(s.ctx, sess)
		if err == nil {
			for _, t := range texts {
				if s.stopped || !s.paneInScope(t.PaneID) {
					continue
				}
				s.scan(sess, SourcePane, t)
			}
		}
	}
	if s.q.IncludeTranscripts && env.Transcripts != nil && !s.stopped && !s.expired() {
		texts, err := env.Transcripts(s.ctx, sess)
		if err == nil {
			for _, t := range texts {
				if s.stopped || !s.paneInScope(t.PaneID) {
					continue
				}
				s.scan(sess, SourceTranscript, t)
			}
		}
	}
	// The shell history belongs to no pane, so a pane-scoped search skips it.
	if s.q.PaneID == "" && env.History != nil && !s.stopped && !s.expired() {
		if t, err := env.History(s.ctx, sess); err == nil && t.Body != "" {
			t.PaneID = ""
			s.scan(sess, SourceHistory, t)
		}
	}
}

func (s *scanner) paneInScope(id string) bool {
	return s.q.PaneID == "" || id == s.q.PaneID
}

// scan matches one document. The whole body is redacted first (multi-line
// detectors such as a PEM block see the block whole, and the redactor then
// withholds credential-shaped lines), and the match runs on each REDACTED
// line (SR-1), so no hit count depends on a secret's characters.
func (s *scanner) scan(sess string, src Source, t Text) {
	if s.expired() {
		return
	}
	size := int64(len(t.Body))
	if size > s.budget {
		s.res.Truncated = true
		s.stopped = true
		return
	}
	s.budget -= size
	s.res.Scanned++
	body := tools.RedactSecrets(withholdPEM(t.Body), s.known)
	for i, line := range strings.Split(body, "\n") {
		if i%256 == 0 && s.expired() {
			return
		}
		line = strings.TrimSuffix(line, "\r")
		loc := s.re.FindStringIndex(line)
		if loc == nil {
			continue
		}
		if len(s.res.Hits) >= MaxHits {
			s.res.Truncated = true
			s.stopped = true
			return
		}
		s.res.Hits = append(s.res.Hits, Hit{
			Session: sess,
			PaneID:  t.PaneID,
			Source:  src,
			When:    t.When,
			Snippet: snippet(line, loc[0], loc[1]),
		})
	}
}

// withholdPEM replaces each line from a private-key BEGIN line through its END
// line (or the end of the text) with pemWithheld.
func withholdPEM(body string) string {
	if !rePEMBegin.MatchString(body) {
		return body
	}
	lines := strings.Split(body, "\n")
	in := false
	for i, l := range lines {
		switch {
		case !in && rePEMBegin.MatchString(l):
			in = true
			lines[i] = pemWithheld
			if rePEMEnd.MatchString(l) {
				in = false
			}
		case in:
			lines[i] = pemWithheld
			if rePEMEnd.MatchString(l) {
				in = false
			}
		}
	}
	return strings.Join(lines, "\n")
}

// snippet cuts at most MaxSnippetBytes of line around the match [start,end),
// on rune boundaries. line is already redacted.
func snippet(line string, start, end int) string {
	if len(line) <= MaxSnippetBytes {
		return line
	}
	from := start - (MaxSnippetBytes-(end-start))/2
	if from > start {
		from = start
	}
	if from < 0 {
		from = 0
	}
	to := from + MaxSnippetBytes
	if to > len(line) {
		to = len(line)
		from = to - MaxSnippetBytes
	}
	for from < to && !utf8.RuneStart(line[from]) {
		from++
	}
	for to > from && to < len(line) && !utf8.RuneStart(line[to]) {
		to--
	}
	return line[from:to]
}
