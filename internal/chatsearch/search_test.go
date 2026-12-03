// SPDX-License-Identifier: Apache-2.0

package chatsearch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// fakeEnv is an in-memory Env: per session, the pane texts, transcripts and
// history.
type fakeEnv struct {
	current     string
	panes       map[string][]Text
	transcripts map[string][]Text
	history     map[string]string
	known       map[string][]string
}

func (f *fakeEnv) env() Env {
	return Env{
		CurrentSession: f.current,
		Sessions: func(context.Context) ([]string, error) {
			seen := map[string]bool{}
			var out []string
			add := func(s string) {
				if !seen[s] {
					seen[s] = true
					out = append(out, s)
				}
			}
			for s := range f.panes {
				add(s)
			}
			for s := range f.transcripts {
				add(s)
			}
			for s := range f.history {
				add(s)
			}
			return out, nil
		},
		Panes: func(_ context.Context, s string) ([]Text, error) { return f.panes[s], nil },
		Transcripts: func(_ context.Context, s string) ([]Text, error) {
			return f.transcripts[s], nil
		},
		History:      func(_ context.Context, s string) (Text, error) { return Text{Body: f.history[s]}, nil },
		KnownSecrets: func(s string) []string { return f.known[s] },
	}
}

func run(t *testing.T, env Env, q Query) Result {
	t.Helper()
	res, err := Search(context.Background(), env, q)
	if err != nil {
		t.Fatalf("Search(%+v): %v", q, err)
	}
	return res
}

func sessionsOf(hits []Hit) map[string]int {
	m := map[string]int{}
	for _, h := range hits {
		m[h.Session]++
	}
	return m
}

func twoSessions() *fakeEnv {
	return &fakeEnv{
		current: "s1",
		panes: map[string][]Text{
			"s1": {{PaneID: "p1", Body: "one needle here\nnothing"}, {PaneID: "p2", Body: "needle two"}},
			"s2": {{PaneID: "q1", Body: "a needle in s2"}},
		},
		history: map[string]string{"s1": "echo needle-history\nls", "s2": "echo needle"},
	}
}

func TestSearchDefaultScopeIsCurrentSession(t *testing.T) {
	f := twoSessions()
	res := run(t, f.env(), Query{Text: "needle"})
	if got := sessionsOf(res.Hits); got["s2"] != 0 || got["s1"] != 3 {
		t.Fatalf("default scope hits = %v, want only s1 (3)", got)
	}
	res = run(t, f.env(), Query{Text: "needle", AllSessions: true})
	if got := sessionsOf(res.Hits); got["s1"] != 3 || got["s2"] != 2 {
		t.Fatalf("AllSessions hits = %v", got)
	}
	res = run(t, f.env(), Query{Text: "needle", Sessions: []string{"s2"}})
	if got := sessionsOf(res.Hits); got["s1"] != 0 || got["s2"] != 2 {
		t.Fatalf("Sessions{s2} hits = %v", got)
	}
}

func TestSearchPaneIDLimitsToOnePane(t *testing.T) {
	f := twoSessions()
	res := run(t, f.env(), Query{Text: "needle", PaneID: "p2"})
	if len(res.Hits) != 1 || res.Hits[0].PaneID != "p2" || res.Hits[0].Source != SourcePane {
		t.Fatalf("PaneID p2 hits = %+v", res.Hits)
	}
}

func TestSearchNoSessionIsAnError(t *testing.T) {
	if _, err := Search(context.Background(), Env{}, Query{Text: "x"}); err == nil {
		t.Fatalf("no current session and no scope: want an error")
	}
	if _, err := Search(context.Background(), twoSessions().env(), Query{Text: "  "}); err == nil {
		t.Fatalf("empty query: want an error")
	}
}

func TestSearchLiteralIsCaseInsensitiveAndNotARegex(t *testing.T) {
	f := &fakeEnv{current: "s", panes: map[string][]Text{"s": {{PaneID: "p", Body: "Hello NEEDLE\naxb\na.b here"}}}}
	if res := run(t, f.env(), Query{Text: "needle"}); len(res.Hits) != 1 || res.Hits[0].Snippet != "Hello NEEDLE" {
		t.Fatalf("case-insensitive literal: %+v", res.Hits)
	}
	if res := run(t, f.env(), Query{Text: "a.b"}); len(res.Hits) != 1 || res.Hits[0].Snippet != "a.b here" {
		t.Fatalf("literal a.b must not match axb: %+v", res.Hits)
	}
}

func TestSearchRegex(t *testing.T) {
	f := &fakeEnv{current: "s", panes: map[string][]Text{"s": {{PaneID: "p", Body: "neeedle7\nneedle\nx"}}}}
	res := run(t, f.env(), Query{Text: `ne+dle\d`, Regex: true})
	if len(res.Hits) != 1 || res.Hits[0].Snippet != "neeedle7" {
		t.Fatalf("regex hits: %+v", res.Hits)
	}
	if _, err := Search(context.Background(), f.env(), Query{Text: `(`, Regex: true}); err == nil {
		t.Fatalf("invalid regex: want an error")
	}
}

func TestSearchTranscriptsOnlyWhenIncluded(t *testing.T) {
	f := &fakeEnv{current: "s", transcripts: map[string][]Text{"s": {{PaneID: "p", Body: "assistant said needle"}}}}
	if res := run(t, f.env(), Query{Text: "needle"}); len(res.Hits) != 0 {
		t.Fatalf("transcripts searched without IncludeTranscripts: %+v", res.Hits)
	}
	res := run(t, f.env(), Query{Text: "needle", IncludeTranscripts: true})
	if len(res.Hits) != 1 || res.Hits[0].Source != SourceTranscript || res.Hits[0].PaneID != "p" {
		t.Fatalf("transcript hits: %+v", res.Hits)
	}
}

func TestSearchCapsHitsAndSetsTruncated(t *testing.T) {
	body := strings.Repeat("needle line\n", MaxHits+100)
	f := &fakeEnv{current: "s", panes: map[string][]Text{"s": {{PaneID: "p", Body: body}}}}
	res := run(t, f.env(), Query{Text: "needle"})
	if len(res.Hits) != MaxHits || !res.Truncated {
		t.Fatalf("hits=%d truncated=%v, want %d true", len(res.Hits), res.Truncated, MaxHits)
	}
	if small := run(t, f.env(), Query{Text: "nothing-matches"}); small.Truncated {
		t.Fatalf("no cap reached but Truncated is set")
	}
}

func TestSearchDeadlineViaContext(t *testing.T) {
	f := twoSessions()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	res, err := Search(ctx, f.env(), Query{Text: "needle"})
	if err != nil {
		t.Fatalf("an expired deadline is a truncated result, not an error: %v", err)
	}
	if !res.Truncated || len(res.Hits) != 0 {
		t.Fatalf("expired deadline: hits=%d truncated=%v", len(res.Hits), res.Truncated)
	}
}

func TestSearchByteBudget(t *testing.T) {
	old := scanByteBudget
	scanByteBudget = 64
	defer func() { scanByteBudget = old }()
	f := &fakeEnv{current: "s", panes: map[string][]Text{"s": {
		{PaneID: "p1", Body: "needle " + strings.Repeat("x", 40)},
		{PaneID: "p2", Body: "needle " + strings.Repeat("y", 40)},
	}}}
	res := run(t, f.env(), Query{Text: "needle"})
	if !res.Truncated || len(res.Hits) != 1 {
		t.Fatalf("byte budget: hits=%d truncated=%v", len(res.Hits), res.Truncated)
	}
}

func TestSnippetIsCappedAndUTF8Safe(t *testing.T) {
	line := strings.Repeat("é", 500) + "NEEDLE" + strings.Repeat("ü", 500)
	f := &fakeEnv{current: "s", panes: map[string][]Text{"s": {{PaneID: "p", Body: line}}}}
	res := run(t, f.env(), Query{Text: "needle"})
	if len(res.Hits) != 1 {
		t.Fatalf("hits: %d", len(res.Hits))
	}
	s := res.Hits[0].Snippet
	if len(s) > MaxSnippetBytes || !utf8.ValidString(s) || !strings.Contains(s, "NEEDLE") {
		t.Fatalf("snippet len=%d valid=%v contains=%v", len(s), utf8.ValidString(s), strings.Contains(s, "NEEDLE"))
	}
}

// ---------------------------------------------------------------------------
// R-3 / SR-1: redaction. Every value below is FAKE (AWS's documented example
// key id, a made-up GitHub token shape, a made-up ##secret, a made-up PEM
// body). They are assembled from pieces so this source file itself does not
// carry a detector-shaped string.
// ---------------------------------------------------------------------------

const (
	fakeAWS     = "AK" + "IA" + "IOSFODNN7" + "EXAMPLE"
	fakeGH      = "gh" + "p_" + "Zq7Xw2Mz9Kp4Vl8Nr3Ty6Bh1Cj5Df0Gs9Ae2"
	fakeKnown   = "Hv3Rq8Lw5Tz2Nc6Y"
	fakePEMBody = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7"
	pemBegin    = "-----BEGIN " + "PRIVATE KEY-----"
	pemEnd      = "-----END " + "PRIVATE KEY-----"
)

var plantedSecrets = []string{fakeAWS, fakeGH, fakeKnown, fakePEMBody}

func plantedBody(withEnd bool) string {
	b := "deploy checkpoint alpha " + fakeAWS + "\n" +
		"deploy checkpoint alpha " + fakeGH + "\n" +
		"deploy checkpoint alpha " + fakeKnown + "\n" +
		pemBegin + "\n" + fakePEMBody + "\n"
	if withEnd {
		b += pemEnd + "\n"
	}
	return b + "deploy checkpoint alpha done\n"
}

func plantedEnv() Env {
	f := &fakeEnv{
		current:     "s",
		panes:       map[string][]Text{"s": {{PaneID: "p", Body: plantedBody(true)}}},
		transcripts: map[string][]Text{"s": {{PaneID: "p", Body: plantedBody(true)}}},
		// History is one entry per line, so the PEM block has no END here.
		history: map[string]string{"s": plantedBody(false)},
		known:   map[string][]string{"s": {fakeKnown}},
	}
	return f.env()
}

func plantedQuery(text string, regex bool) Query {
	return Query{Text: text, Regex: regex, IncludeTranscripts: true}
}

// grams returns every substring of s longer than 3 bytes.
func grams(s string) []string {
	var out []string
	for n := 4; n <= len(s); n++ {
		for i := 0; i+n <= len(s); i++ {
			out = append(out, s[i:i+n])
		}
	}
	return out
}

// assertNoSecretIn fails when text carries any piece longer than 3 chars of a
// planted secret (case-insensitively, as the search matches), or the PEM header.
func assertNoSecretIn(t *testing.T, where, text string) {
	t.Helper()
	low := strings.ToLower(text)
	for _, sec := range plantedSecrets {
		for _, g := range grams(sec) {
			if strings.Contains(low, strings.ToLower(g)) {
				t.Fatalf("%s carries %q, a piece of a planted secret", where, g)
			}
		}
	}
	if strings.Contains(text, "BEGIN "+"PRIVATE KEY") {
		t.Fatalf("%s carries the PEM header", where)
	}
}

func TestSearchRedactsEverySource(t *testing.T) {
	res, err := Search(context.Background(), plantedEnv(), plantedQuery("checkpoint", false))
	if err != nil {
		t.Fatal(err)
	}
	bySource := map[Source]int{}
	for _, h := range res.Hits {
		bySource[h.Source]++
		assertNoSecretIn(t, fmt.Sprintf("hit %s/%s", h.Source, h.PaneID), h.Snippet)
	}
	for _, s := range []Source{SourcePane, SourceTranscript, SourceHistory} {
		if bySource[s] == 0 {
			t.Fatalf("no hit from %s for the nearby word: %+v", s, res.Hits)
		}
	}
	// Every line of every source, through a match-everything regex.
	res, err = Search(context.Background(), plantedEnv(), plantedQuery(".", true))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 {
		t.Fatalf("match-all regex found nothing")
	}
	for _, h := range res.Hits {
		assertNoSecretIn(t, "match-all hit", h.Snippet)
	}
}

// SR-1: the match runs on the redacted line, so no piece of a secret can be
// confirmed by a hit count.
func TestSearchForAPieceOfASecretFindsNothing(t *testing.T) {
	env := plantedEnv()
	for _, sec := range plantedSecrets {
		for _, g := range grams(sec) {
			res, err := Search(context.Background(), env, plantedQuery(g, false))
			if errors.Is(err, ErrSecretQuery) {
				continue // a refusal is zero hits too
			}
			if err != nil {
				t.Fatalf("query %q: %v", g, err)
			}
			if len(res.Hits) != 0 {
				t.Fatalf("query %q (a piece of a planted secret) got %d hits", g, len(res.Hits))
			}
		}
	}
}

func TestSearchPrefixRegexFindsNothing(t *testing.T) {
	for _, re := range []string{`AKIA[A-Z0-9]{2}`, `ghp_[A-Za-z0-9]{3}`, `Hv3R[a-z0-9]`, `MIIE[A-Za-z]`, `(?i)akia[a-z0-9]{2}`, `PRIVATE KEY`} {
		res, err := Search(context.Background(), plantedEnv(), plantedQuery(re, true))
		if errors.Is(err, ErrSecretQuery) {
			continue
		}
		if err != nil {
			t.Fatalf("regex %q: %v", re, err)
		}
		if len(res.Hits) != 0 {
			t.Fatalf("prefix regex %q got %d hits", re, len(res.Hits))
		}
	}
}

// R-2: a query that is (or contains) a secret is refused.
func TestSearchRefusesASecretQuery(t *testing.T) {
	for _, q := range []string{fakeAWS, fakeGH, fakeKnown, "look for " + fakeKnown + " please", pemBegin} {
		_, err := Search(context.Background(), plantedEnv(), plantedQuery(q, false))
		if !errors.Is(err, ErrSecretQuery) {
			t.Fatalf("query %q: err = %v, want ErrSecretQuery", q, err)
		}
	}
}
