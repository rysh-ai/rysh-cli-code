// SPDX-License-Identifier: Apache-2.0

package review

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// Design 139 r6 (row 15851 N-4, and N-6, N-7 found while fixing it): what a
// finding says is posted as text GitHub renders, so a mention, an issue or
// pull reference and an issue or pull URL must end up inside a code span as
// GitHub parses it, whatever backticks the agent wrote and wherever the cap
// cuts. (r7, row 15864 LOW-6: fenced blocks are no longer skipped, see
// prreview_r7_test.go.)

var (
	liveMention = regexp.MustCompile("(^|[^A-Za-z0-9_.+-])@[A-Za-z0-9]")
	liveRef     = regexp.MustCompile(`(^|[^A-Za-z0-9_./-])((?:[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+)?#[0-9]+|GH-[0-9]+)\b`)
	liveURL     = regexp.MustCompile("(?i)(https?://|www\\.)[^\\s`]*/(issues|pulls?|discussions)/[0-9]")
)

// outsideCode is s with every inline code span (CommonMark: a backtick run
// closes only on the next run of the same length; a backslash-escaped
// backtick outside a span is a literal) replaced by one space.
func outsideCode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		switch {
		case s[i] == '\\' && i+1 < len(s) && s[i+1] == '`':
			b.WriteString("\\`")
			i += 2
		case s[i] == '`':
			j := i
			for j < len(s) && s[j] == '`' {
				j++
			}
			n, end := j-i, -1
			for k := j; k < len(s); {
				if s[k] != '`' {
					k++
					continue
				}
				m := k
				for m < len(s) && s[m] == '`' {
					m++
				}
				if m-k == n {
					end = m
					break
				}
				k = m
			}
			if end < 0 { // no closer: the run is literal text
				b.WriteString(s[i:j])
				i = j
				continue
			}
			b.WriteByte(' ')
			i = end
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

// liveLinks lists what GitHub would ping or link in s outside code spans.
func liveLinks(s string) []string {
	t := outsideCode(s)
	var live []string
	for _, re := range []*regexp.Regexp{liveMention, liveRef, liveURL} {
		live = append(live, re.FindAllString(t, -1)...)
	}
	return live
}

func TestFindingBodiesNeutralizeIssueURLs(t *testing.T) {
	body := "see https://github.com/acme/widgets/issues/7, www.github.com/acme/widgets/pull/8#discussion_r1 and " +
		"http://ghe.example.com:8443/acme/widgets/pull/9/files; keep https://github.com/acme/widgets/blob/main/a.go"
	out := plainText(body)
	if live := liveLinks(out); len(live) != 0 {
		t.Errorf("live links %q in:\n%s", live, out)
	}
	for _, keep := range []string{"https://github.com/acme/widgets/issues/7", "www.github.com/acme/widgets/pull/8",
		"http://ghe.example.com:8443/acme/widgets/pull/9", " https://github.com/acme/widgets/blob/main/a.go"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
}

func TestNeutralizedRefsStayCodeAroundAgentBackticks(t *testing.T) {
	for _, in := range []string{
		"`x @bob`",                      // the agent's own span around a mention
		"a ` b @bob and #12",            // a lone backtick before it
		"`see #12` then GH-9`",          // a span, then a lone backtick
		"@acme/tools#45",                // a mention running into a reference
		"\\`x @bob\\`",                  // escaped backticks are text
		"x`y`@bob",                      // a span right before
		"`a` @bob `b` acme/tools#45 ``", // spans and a double run around
		"`@bob`",                        // already code
		"`` `@bob` and #12 ``",          // double run around single ones
		"see `https://github.com/acme/widgets/pull/8 here`",
	} {
		out := plainText(in)
		if live := liveLinks(out); len(live) != 0 {
			t.Errorf("plainText(%q) = %q leaves %q live", in, out, live)
		}
		for _, keep := range []string{"@bob", "#12", "GH-9", "tools#45", "pull/8"} {
			if strings.Contains(in, keep) && !strings.Contains(out, keep) {
				t.Errorf("plainText(%q) = %q lost %q", in, out, keep)
			}
		}
	}
}

func TestCappedBodyNeverReopensAMention(t *testing.T) {
	// The cut of the posted text must not fall inside a wrap: "`@bo…" would
	// leave @bo, another user, live.
	comment := strings.Repeat("x", MaxReviewCommentBody-6) + " @bobby tail"
	summary := strings.Repeat("s", MaxReviewSummary-6) + " @bobby tail"
	p := PlanReview(Findings{Summary: summary, Comments: []ReviewComment{{Path: "a.go", Line: 2, Side: "RIGHT", Body: comment}}}, planFiles)
	if len(p.Comments) != 1 {
		t.Fatalf("comment dropped: %+v", p)
	}
	c := p.Comments[0].Body
	if n := utf8.RuneCountInString(c); n > MaxReviewCommentBody {
		t.Errorf("comment = %d runes, cap %d", n, MaxReviewCommentBody)
	}
	if live := liveLinks(c); len(live) != 0 {
		t.Errorf("capped comment leaves %q live:\n…%s", live, c[len(c)-40:])
	}
	sum, _, _ := strings.Cut(p.Body, "\n\n---\n")
	if n := utf8.RuneCountInString(sum); n > MaxReviewSummary {
		t.Errorf("summary = %d runes, cap %d", n, MaxReviewSummary)
	}
	if live := liveLinks(sum); len(live) != 0 {
		t.Errorf("capped summary leaves %q live:\n…%s", live, sum[len(sum)-40:])
	}
}
