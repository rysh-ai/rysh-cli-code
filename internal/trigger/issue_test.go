// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// ISSUE-FILE: ##trigger issue files a new issue where the trigger is pinned.
// ---------------------------------------------------------------------------

func TestCheckIssue(t *testing.T) {
	gh := Spec{Source: SourceGitHubIssues, Label: "agent", Repo: "acme/web", ReplyToken: "GH_ISSUES_TOKEN"}
	lin := Spec{Source: SourceLinear, Label: "agent", Team: "ENG", ReplyToken: "LINEAR_API_KEY"}
	ok := Issue{Title: "Login 500s on retry", Body: "steps"}
	with := func(s Spec, f func(*Spec)) Spec { f(&s); return s }
	cases := []struct {
		name string
		spec Spec
		is   Issue
		want string // "" = accepted; else a word the refusal carries
	}{
		{"github pinned repo", gh, ok, ""},
		{"linear pinned team", lin, ok, ""},
		{"github body optional", gh, Issue{Title: "t"}, ""},
		{"github no repo: not pinned", with(gh, func(s *Spec) { s.Repo = "" }), ok, "--repo"},
		{"linear no team: not pinned", with(lin, func(s *Spec) { s.Team = "" }), ok, "--team"},
		{"no write token", with(gh, func(s *Spec) { s.ReplyToken = "" }), ok, "token"},
		{"jira not yet", Spec{Source: SourceJira, Label: "agent", Site: "acme.atlassian.net", Project: "ENG", ReplyToken: "T"}, ok, "GitHub and Linear"},
		{"gitlab not yet", Spec{Source: SourceGitLabIssues, Label: "agent", Repo: "acme/web", ReplyToken: "T"}, ok, "GitHub and Linear"},
		{"empty title", gh, Issue{Title: "  \x07 "}, "title"},
		{"title too long", gh, Issue{Title: strings.Repeat("t", 257)}, "title"},
		{"linear fires on its own new issue", with(lin, func(s *Spec) { s.Label = "" }), ok, "fire"},
		{"github on opened with a label filter is fine", with(gh, func(s *Spec) { s.On = []string{"opened", "labeled"} }), ok, ""},
		{"github repo with dot segment", with(gh, func(s *Spec) { s.Repo = "acme/.." }), ok, "--repo"},
	}
	for _, c := range cases {
		err := CheckIssue(c.spec, c.is)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.want != "" && err == nil:
			t.Errorf("%s: accepted; want a refusal naming %q", c.name, c.want)
		case c.want != "" && !strings.Contains(err.Error(), c.want):
			t.Errorf("%s: refusal %q does not name %q", c.name, err, c.want)
		}
	}
}

func TestIssueBody(t *testing.T) {
	b := IssueBody("found while fixing #12\u202e\x07 " + strings.Repeat("n", 9000))
	if !strings.HasPrefix(b, "rysh: an agent filed this issue.\n") {
		t.Errorf("body does not start with the fixed line: %.60q", b)
	}
	if strings.ContainsAny(b, "\u202e\x07") {
		t.Errorf("body keeps control or bidi characters")
	}
	if len(b) > 8100 {
		t.Errorf("body is %d bytes; want the 8000 cap", len(b))
	}
	if got := IssueBody(""); got != "rysh: an agent filed this issue." {
		t.Errorf("IssueBody(\"\") = %q", got)
	}
}

func TestFileGitHub(t *testing.T) {
	f := newFakeTracker(t, func(w http.ResponseWriter, r fakeReq) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"number":7,"html_url":"https://github.com/acme/web/issues/7"}`)
	})
	s := Spec{Source: SourceGitHubIssues, Label: "agent", Repo: "acme/web", ReplyToken: "GH_ISSUES_TOKEN"}
	got, err := f.reporter().File(context.Background(), s, ghToken, Issue{Title: "Login 500s\x07", Body: "steps"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Ref != "#7" || got.URL != "https://github.com/acme/web/issues/7" {
		t.Errorf("filed = %+v", got)
	}
	reqs := f.requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	r := reqs[0]
	if r.Method != http.MethodPost || r.Path != "/repos/acme/web/issues" || r.Auth != "Bearer "+string(ghToken) {
		t.Errorf("request = %s %s (auth ok %v)", r.Method, r.Path, r.Auth == "Bearer "+string(ghToken))
	}
	if r.Body["title"] != "Login 500s" || !strings.HasPrefix(bodyText(r), "rysh: an agent filed this issue.") {
		t.Errorf("sent title %q body %.60q", r.Body["title"], bodyText(r))
	}
	if len(r.Body) != 2 {
		t.Errorf("sent fields %v; want title and body only (no labels, assignees)", r.Body)
	}
}

func TestFileGitHubErrorsCarryNoAnswer(t *testing.T) {
	f := newFakeTracker(t, func(w http.ResponseWriter, r fakeReq) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"message":"answer-marker"}`)
	})
	s := Spec{Source: SourceGitHubIssues, Label: "agent", Repo: "acme/web", ReplyToken: "T"}
	_, err := f.reporter().File(context.Background(), s, ghToken, Issue{Title: "t"})
	if err == nil || !strings.Contains(err.Error(), "422") || strings.Contains(err.Error(), "answer-marker") || strings.Contains(err.Error(), string(ghToken)) {
		t.Errorf("err = %v; want the step and status only", err)
	}
}

func TestFileGitHubRefusesAForeignLink(t *testing.T) {
	f := newFakeTracker(t, func(w http.ResponseWriter, r fakeReq) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"number":7,"html_url":"javascript:alert(1)"}`)
	})
	s := Spec{Source: SourceGitHubIssues, Label: "agent", Repo: "acme/web", ReplyToken: "T"}
	got, err := f.reporter().File(context.Background(), s, ghToken, Issue{Title: "t"})
	if err != nil || got.Ref != "#7" || got.URL != "" {
		t.Errorf("filed = %+v, %v; want #7 with no link", got, err)
	}
}

func TestFileLinear(t *testing.T) {
	f := newFakeTracker(t, func(w http.ResponseWriter, r fakeReq) {
		q, _ := r.Body["query"].(string)
		switch {
		case strings.Contains(q, "teams"):
			_, _ = io.WriteString(w, `{"data":{"teams":{"nodes":[{"id":"team-uuid-1"}]}}}`)
		case strings.Contains(q, "issueCreate"):
			_, _ = io.WriteString(w, `{"data":{"issueCreate":{"success":true,"issue":{"identifier":"ENG-42","url":"https://linear.app/acme/issue/ENG-42"}}}}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	s := Spec{Source: SourceLinear, Label: "agent", Team: "ENG", ReplyToken: "LINEAR_API_KEY"}
	got, err := f.reporter().File(context.Background(), s, linearToken, Issue{Title: "Flaky export", Body: "seen twice"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Ref != "ENG-42" || got.URL != "https://linear.app/acme/issue/ENG-42" {
		t.Errorf("filed = %+v", got)
	}
	reqs := f.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2 (team id, create)", len(reqs))
	}
	vars, _ := reqs[1].Body["variables"].(map[string]any)
	if vars["teamId"] != "team-uuid-1" || vars["title"] != "Flaky export" || !strings.HasPrefix(vars["description"].(string), "rysh: an agent filed this issue.") {
		t.Errorf("create variables = %v", vars)
	}
	if reqs[0].Auth != string(linearToken) {
		t.Errorf("Linear auth header is not the key")
	}
}

func TestFileLinearUnknownTeam(t *testing.T) {
	f := newFakeTracker(t, func(w http.ResponseWriter, r fakeReq) {
		_, _ = io.WriteString(w, `{"data":{"teams":{"nodes":[]}}}`)
	})
	s := Spec{Source: SourceLinear, Label: "agent", Team: "ENG", ReplyToken: "T"}
	if _, err := f.reporter().File(context.Background(), s, linearToken, Issue{Title: "t"}); err == nil || !strings.Contains(err.Error(), "ENG") {
		t.Errorf("err = %v; want a refusal naming the team", err)
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("requests = %d; want 1 (no create without a team)", n)
	}
}

// No self-loop on GitHub (security-lead-rysh-code ISSUE-FILE point 1): a
// GitHub trigger needs --label or --assignee, and a filed issue carries
// neither, so even a trigger on "opened" in the same repo does not fire on
// it; a spec with no filter is refused.
func TestFiledGitHubIssueDoesNotFireItsTrigger(t *testing.T) {
	s := Spec{Source: SourceGitHubIssues, Label: "agent", On: []string{"opened", "labeled"}, Repo: "acme/web", ReplyToken: "T"}
	if err := CheckIssue(s, Issue{Title: "t"}); err != nil {
		t.Fatalf("label-gated trigger on opened refused: %v", err)
	}
	if tk, _ := MatchGitHub(s, "issues", ghPayload("opened", "", "maint", "maint", "OWNER")); tk != nil {
		t.Errorf("an opened issue with no label fired the trigger")
	}
	s.Label = ""
	if err := CheckIssue(s, Issue{Title: "t"}); err == nil || !strings.Contains(err.Error(), "fire") {
		t.Errorf("GitHub trigger on opened with no filter: %v; want the self-loop refusal", err)
	}
}

// The tracker client takes no proxy from the environment and follows no
// redirect (security-lead-rysh-code ISSUE-FILE point 2, 16099 class): the
// write token goes to the pinned host only.
func TestReporterClientNoEnvProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	r := NewReporter()
	tr, ok := r.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Reporter transport is %T; want its own *http.Transport (the default one reads the env proxy)", r.client.Transport)
	}
	if tr.Proxy != nil {
		req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/acme/web/issues", nil)
		if u, _ := tr.Proxy(req); u != nil {
			t.Errorf("Reporter sends through the env proxy %s", u.Host)
		}
	}
	if r.client.CheckRedirect == nil {
		t.Errorf("Reporter follows redirects")
	}
}

// The body cap counts bytes (point 3): multi-byte text is cut on a rune
// boundary at the cap, after redaction (redaction runs in the daemon before
// File builds the body).
func TestIssueBodyCapsBytes(t *testing.T) {
	b := IssueBody(strings.Repeat("é", 6000)) // 12000 bytes
	rest := strings.TrimPrefix(b, "rysh: an agent filed this issue.\n")
	if len(rest) > 8000 {
		t.Errorf("body is %d bytes after the first line; want at most 8000", len(rest))
	}
	if !utf8.ValidString(b) {
		t.Errorf("cap cut a rune")
	}
}
