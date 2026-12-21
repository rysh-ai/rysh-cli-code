// SPDX-License-Identifier: Apache-2.0

package review

// prreview.go — design 139 (PR-REVIEW a): the daemon posts one COMMENT
// review on a pull request from a reviewer agent's findings; the agent never
// holds the token. The findings come from an agent that read an untrusted
// diff, so they are parsed strictly, kept only on lines of that diff, and
// posted as plain text: nothing GitHub fetches by itself, no mention that
// pings a person, no one-click suggestion, no hidden characters.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Review caps (design 139 step 3).
const (
	MaxReviewComments    = 50
	MaxReviewCommentBody = 2000
	MaxReviewSummary     = 4000
	MaxFindingsBytes     = 256 << 10
)

// ReviewComment is one line comment of a review: a file of the PR's diff, a
// line on that side of it (RIGHT new, LEFT old) and plain text.
type ReviewComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side"`
	Body string `json:"body"`
}

// PRFile is one file of a pull request's diff as GitHub reports it.
type PRFile struct {
	Path   string
	Status string
	Patch  string
}

// Findings is what the reviewer agent writes: one summary, line comments.
type Findings struct {
	Summary  string          `json:"summary"`
	Comments []ReviewComment `json:"comments"`
}

// ReviewPlan is the review the daemon would post and what it left out.
type ReviewPlan struct {
	Body     string
	Comments []ReviewComment
	Dropped  int
}

// maxPRFilePages bounds PRFiles: GitHub lists at most 3000 files of a pull
// request, 100 a page.
const maxPRFilePages = 30

// PRFiles reads every file of PR n's diff.
func (g *GitHub) PRFiles(ctx context.Context, n int) ([]PRFile, error) {
	if n <= 0 {
		return nil, fmt.Errorf("%w: bad pull request number", ErrGitHub)
	}
	var out []PRFile
	for page := 1; page <= maxPRFilePages; page++ {
		var fs []struct {
			Filename string `json:"filename"`
			Status   string `json:"status"`
			Patch    string `json:"patch"`
		}
		q := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		if err := g.do(ctx, http.MethodGet, "/pulls/"+strconv.Itoa(n)+"/files", q, nil, &fs); err != nil {
			return nil, err
		}
		for _, f := range fs {
			out = append(out, PRFile{Path: f.Filename, Status: f.Status, Patch: f.Patch})
		}
		if len(fs) < 100 {
			return out, nil
		}
	}
	return out, nil
}

// CreateReview posts ONE review on PR n at sha with event COMMENT.
func (g *GitHub) CreateReview(ctx context.Context, n int, sha, body string, cs []ReviewComment) (int64, error) {
	if n <= 0 || !shaRe(sha) {
		return 0, fmt.Errorf("%w: bad review request", ErrGitHub)
	}
	if body == "" && len(cs) == 0 {
		return 0, fmt.Errorf("%w: an empty review", ErrGitHub)
	}
	if len(cs) > MaxReviewComments || utf8.RuneCountInString(body) > MaxReviewSummary+reviewFooterRoom {
		return 0, fmt.Errorf("%w: a review over the caps", ErrGitHub)
	}
	for _, c := range cs {
		if c.Path == "" || c.Line < 1 || (c.Side != sideRight && c.Side != sideLeft) || c.Body == "" ||
			utf8.RuneCountInString(c.Body) > MaxReviewCommentBody {
			return 0, fmt.Errorf("%w: a bad review comment", ErrGitHub)
		}
	}
	if cs == nil {
		cs = []ReviewComment{}
	}
	// The event is fixed here: an agent's review never approves or asks for
	// changes.
	req := struct {
		CommitID string          `json:"commit_id"`
		Body     string          `json:"body"`
		Event    string          `json:"event"`
		Comments []ReviewComment `json:"comments"`
	}{sha, body, "COMMENT", cs}
	var r struct {
		ID int64 `json:"id"`
	}
	if err := g.do(ctx, http.MethodPost, "/pulls/"+strconv.Itoa(n)+"/reviews", nil, req, &r); err != nil {
		return 0, err
	}
	if r.ID <= 0 {
		return 0, fmt.Errorf("%w: %s#%d: unreadable review reply", ErrGitHub, g.Repo(), n)
	}
	return r.ID, nil
}

// ParseFindings reads the agent's findings file, strictly.
func ParseFindings(raw []byte) (Findings, error) {
	if len(raw) > MaxFindingsBytes {
		return Findings{}, errors.New("review: findings over the size cap")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f Findings
	if err := dec.Decode(&f); err != nil {
		return Findings{}, fmt.Errorf("review: unreadable findings: %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return Findings{}, errors.New("review: findings carry trailing data")
	}
	return f, nil
}

const (
	sideRight = "RIGHT"
	sideLeft  = "LEFT"
	// reviewFooterRoom is what PlanReview adds below the summary.
	reviewFooterRoom = 500
)

// diffLines is the lines of one file's patch a comment may sit on: new-side
// lines (added or context) and old-side lines (removed or context).
type diffLines struct{ right, left map[int]bool }

var hunkRe = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

func parsePatch(patch string) diffLines {
	d := diffLines{right: map[int]bool{}, left: map[int]bool{}}
	oldN, newN, in := 0, 0, false
	for _, ln := range strings.Split(patch, "\n") {
		if m := hunkRe.FindStringSubmatch(ln); m != nil {
			oldN, _ = strconv.Atoi(m[1])
			newN, _ = strconv.Atoi(m[2])
			in = true
			continue
		}
		if !in || ln == "" {
			continue
		}
		switch ln[0] {
		case '+':
			d.right[newN] = true
			newN++
		case '-':
			d.left[oldN] = true
			oldN++
		case ' ':
			d.right[newN], d.left[oldN] = true, true
			newN++
			oldN++
		}
	}
	return d
}

// PlanReview keeps the findings that sit on a line of the diff, as plain
// text within the caps, and says how many it left out.
func PlanReview(f Findings, files []PRFile) ReviewPlan {
	lines := map[string]diffLines{}
	for _, pf := range files {
		if pf.Patch != "" {
			lines[pf.Path] = parsePatch(pf.Patch)
		}
	}
	var p ReviewPlan
	offDiff, empty, over := 0, 0, 0
	for _, c := range f.Comments {
		side := c.Side
		if side == "" {
			side = sideRight
		}
		body := plainCapped(c.Body, MaxReviewCommentBody)
		d, ok := lines[c.Path]
		switch {
		case strings.TrimSpace(body) == "":
			empty++
		case !ok || (side != sideRight && side != sideLeft) ||
			(side == sideRight && !d.right[c.Line]) || (side == sideLeft && !d.left[c.Line]):
			offDiff++
		case len(p.Comments) >= MaxReviewComments:
			over++
		default:
			p.Comments = append(p.Comments, ReviewComment{Path: c.Path, Line: c.Line, Side: side, Body: body})
		}
	}
	p.Dropped = offDiff + empty + over
	var b strings.Builder
	if s := strings.TrimSpace(plainCapped(f.Summary, MaxReviewSummary)); s != "" {
		b.WriteString(s)
		b.WriteString("\n\n")
	}
	b.WriteString("---\nThis review was written by an AI agent (rysh review); it only comments, it never approves or blocks.")
	if offDiff > 0 {
		fmt.Fprintf(&b, "\n%d finding(s) not on a line of this diff were left out.", offDiff)
	}
	if over > 0 {
		fmt.Fprintf(&b, "\n%d finding(s) over the limit of %d comments were left out.", over, MaxReviewComments)
	}
	if empty > 0 {
		fmt.Fprintf(&b, "\n%d empty finding(s) were left out.", empty)
	}
	p.Body = b.String()
	return p
}

// capRunes cuts s to at most n runes, marking the cut.
func capRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

var (
	// mentionRe is an @name GitHub would ping (a user, or org/team); an
	// e-mail address has a word character before the @ and is left alone
	// (mentionAfter).
	mentionRe = regexp.MustCompile("@[A-Za-z0-9][A-Za-z0-9-]*(?:/[A-Za-z0-9][A-Za-z0-9_.-]*)?")
	// issueRefRe is an issue or PR reference GitHub links and notifies:
	// #123, owner/repo#45, GH-123 (row 15847 LOW-2). A word character or a
	// slash before it (refAfter), or one after it, is not a reference.
	issueRefRe = regexp.MustCompile(`(?:[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+)?#[0-9]+\b|GH-[0-9]+\b`)
	// issueURLRe is an issue, pull request or discussion URL, which GitHub
	// links and cross-references like #123 (row 15851 N-4); any host, so a
	// GitHub Enterprise one too.
	issueURLRe = regexp.MustCompile(`(?i:https?://|www\.)[A-Za-z0-9.-]+(?::[0-9]+)?/[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+/(?:issues|pulls?|discussions)/[0-9]+(?:[/#?][A-Za-z0-9_/#?=&%-]*)?`)
	// suggestionRe is a fence that GitHub turns into a one-click commit.
	suggestionRe = regexp.MustCompile("(?mi)^([ \t]*(?:```|~~~)[ \t]*)suggestion\\b")
)

// plainText makes agent text safe to show on GitHub: no control or format
// characters (newlines stay), no image or HTML that GitHub would fetch, no
// mention that pings, no one-click suggestion block.
func plainText(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t' || r == '\u2028' || r == '\u2029':
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		case r == '<':
			return '‹'
		}
		return r
	}, s)
	for strings.Contains(s, "![") {
		s = strings.ReplaceAll(s, "![", "! [")
	}
	s = neutralize(s)
	return suggestionRe.ReplaceAllString(s, "${1}text")
}

// plainCapped is plainText(s) in at most n runes. The cut is made in the
// agent's text before it is made plain, so it never falls inside a code span
// plainText added ("`@bo…" would leave @bo, another user, live; row 15851
// N-7); it moves back until the plain text fits.
func plainCapped(s string, n int) string {
	out := plainText(s)
	if utf8.RuneCountInString(out) <= n {
		return out
	}
	for k := n; k > 1; {
		out = plainText(capRunes(s, k))
		c := utf8.RuneCountInString(out)
		if c <= n {
			return out
		}
		k -= c - n
	}
	return "…"
}

// neutralize puts every mention, issue or pull reference and issue or pull
// URL in s inside a code span. A code span closes only on a backtick run of
// its own length, so each one is wrapped in a run one longer than any run in
// s: no backtick the agent wrote can pair with one of ours and leave the text
// between live (row 15851 N-6). A space keeps an adjacent backtick of the
// agent's from joining our run. Fenced blocks are not skipped (row 15864
// LOW-6): which fence GitHub sees depends on list and container nesting, and
// a skipped block that GitHub ended earlier leaves the text after it live. A
// wrap inside a block shows backticks there and pings no one; the wrapped
// line has text after its run, so it never opens or closes a fence.
func neutralize(s string) string {
	return wrapLinks(s, strings.Repeat("`", longestRun(s, '`')+1))
}

// wrapLinks wraps each live mention, reference or URL of s in fence.
func wrapLinks(s, fence string) string {
	type span struct{ a, b int }
	var spans []span
	find := func(re *regexp.Regexp, after func(byte) bool) {
		for pos := 0; pos < len(s); {
			loc := re.FindStringIndex(s[pos:])
			if loc == nil {
				return
			}
			a, z := pos+loc[0], pos+loc[1]
			if a > 0 && !after(s[a-1]) {
				pos = a + 1
				continue
			}
			spans = append(spans, span{a, z})
			pos = z
		}
	}
	find(mentionRe, mentionAfter)
	find(issueRefRe, refAfter)
	find(issueURLRe, func(byte) bool { return true })
	if len(spans) == 0 {
		return s
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].a < spans[j].a })
	merged := spans[:1]
	for _, sp := range spans[1:] {
		if last := &merged[len(merged)-1]; sp.a <= last.b { // overlapping or touching: one span
			last.b = max(last.b, sp.b)
			continue
		}
		merged = append(merged, sp)
	}
	var b strings.Builder
	prev := 0
	for _, sp := range merged {
		b.WriteString(s[prev:sp.a])
		if sp.a > 0 && s[sp.a-1] == '`' {
			b.WriteByte(' ')
		}
		b.WriteString(fence + s[sp.a:sp.b] + fence)
		if sp.b < len(s) && s[sp.b] == '`' {
			b.WriteByte(' ')
		}
		prev = sp.b
	}
	b.WriteString(s[prev:])
	return b.String()
}

// mentionAfter: an @ after a word character, '.', '+' or '-' is an e-mail
// address, not a mention.
func mentionAfter(c byte) bool { return !isWordByte(c) && c != '.' && c != '+' && c != '-' }

// refAfter: a reference after a word character, '.', '/' or '-' is part of
// something else (a#1 is not a reference).
func refAfter(c byte) bool { return !isWordByte(c) && c != '.' && c != '/' && c != '-' }

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

// longestRun is the length of the longest run of c in s.
func longestRun(s string, c byte) int {
	best, cur := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			cur++
			best = max(best, cur)
		} else {
			cur = 0
		}
	}
	return best
}

// Findings markers: the reviewer agent cannot write a file (plan-first), so
// it prints its findings as one JSON block between these lines in its answer.
const (
	FindingsBegin = "BEGIN RYSH REVIEW FINDINGS"
	FindingsEnd   = "END RYSH REVIEW FINDINGS"
)

// ExtractFindings takes the LAST marked block of the agent's own messages
// (oldest first) and parses it strictly. The last BEGIN decides: if it is
// not closed, nothing earlier is used instead.
func ExtractFindings(assistantTexts []string) (Findings, error) {
	for i := len(assistantTexts) - 1; i >= 0; i-- {
		t := assistantTexts[i]
		b := strings.LastIndex(t, FindingsBegin)
		if b < 0 {
			continue
		}
		rest := t[b+len(FindingsBegin):]
		e := strings.Index(rest, FindingsEnd)
		if e < 0 {
			return Findings{}, errors.New("review: the last findings block is not closed")
		}
		return ParseFindings([]byte(strings.TrimSpace(rest[:e])))
	}
	return Findings{}, errors.New("review: no findings block in the agent's answer")
}
