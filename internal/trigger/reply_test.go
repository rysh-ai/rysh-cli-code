// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Specs (G2c: replies)
// ---------------------------------------------------------------------------

func TestSpecValidateReply(t *testing.T) {
	cases := []struct {
		name string
		spec Spec
		ok   bool
	}{
		{"linear done state", Spec{Source: SourceLinear, Label: "agent", ReplyToken: "LINEAR_API_KEY", DoneState: "In Review"}, true},
		{"jira done state", Spec{Source: SourceJira, Label: "agent", Site: "acme.atlassian.net", ReplyToken: "JIRA_TOKEN", DoneState: "Done"}, true},
		{"github reply token", Spec{Source: SourceGitHubIssues, Label: "agent", ReplyToken: "GH_ISSUES_TOKEN"}, true},
		{"github done state", Spec{Source: SourceGitHubIssues, Label: "agent", ReplyToken: "T", DoneState: "closed"}, false},
		{"gitlab done state", Spec{Source: SourceGitLabIssues, Label: "agent", ReplyToken: "T", DoneState: "closed"}, false},
		{"done state without token", Spec{Source: SourceLinear, Label: "agent", DoneState: "Done"}, false},
		{"bad token name", Spec{Source: SourceLinear, Label: "agent", ReplyToken: "lin key"}, false},
		{"done state with brackets", Spec{Source: SourceLinear, Label: "agent", ReplyToken: "K", DoneState: "Done]"}, false},
		{"done state too long", Spec{Source: SourceJira, Label: "agent", Site: "acme.atlassian.net", ReplyToken: "K", DoneState: strings.Repeat("d", 51)}, false},
		{"gitlab self-managed site", Spec{Source: SourceGitLabIssues, Label: "agent", Site: "git.acme.com"}, true},
		{"gitlab bad site", Spec{Source: SourceGitLabIssues, Label: "agent", Site: "https://git.acme.com"}, false},
	}
	for _, c := range cases {
		if err := c.spec.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: Validate() = %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

func TestMatchGitLabPinnedSite(t *testing.T) {
	pinned := Spec{Source: SourceGitLabIssues, Label: "agent", Site: "git.acme.com"}
	if tk, why := MatchGitLab(pinned, "Issue Hook", glPayload("open", "https://git.acme.com/acme/platform/web", []string{"agent"}, nil, nil)); tk == nil {
		t.Fatalf("pinned host: not fired: %s", why)
	}
	for _, web := range []string{glWeb, "https://git.acme.com.evil.example/acme/platform/web"} {
		if tk, _ := MatchGitLab(pinned, "Issue Hook", glPayload("open", web, []string{"agent"}, nil, nil)); tk != nil {
			t.Errorf("web_url %s fired a trigger pinned to git.acme.com", web)
		}
	}
}

// ---------------------------------------------------------------------------
// Reply text
// ---------------------------------------------------------------------------

func TestValidatePR(t *testing.T) {
	for _, ok := range []string{"https://github.com/acme/web/pull/9", "https://gitlab.com/acme/web/-/merge_requests/3"} {
		if err := ValidatePR(ok); err != nil {
			t.Errorf("ValidatePR(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"http://github.com/acme/web/pull/9", "javascript:alert(1)", "https://", "https://a b/c",
		"https://x/\u202e", "https://x/\n", "https://x/" + strings.Repeat("a", 300), "github.com/acme/web/pull/9"} {
		if err := ValidatePR(bad); err == nil {
			t.Errorf("ValidatePR(%q) accepted", bad)
		}
	}
}

func TestReplyBody(t *testing.T) {
	b := ReplyBody(Reply{PR: "https://github.com/acme/web/pull/9", Note: "fixed [the] timeout\u202e\x07 " + strings.Repeat("n", 2000)})
	if !strings.HasPrefix(b, "rysh: the agent marked this ticket done.") {
		t.Errorf("body does not start with the fixed line: %.60q", b)
	}
	if !strings.Contains(b, "PR: https://github.com/acme/web/pull/9") {
		t.Error("PR line missing")
	}
	if strings.ContainsAny(b, "[]\u202e\x07") {
		t.Error("note was not cleaned")
	}
	if len([]rune(b)) > 1200 {
		t.Errorf("body is %d runes; the note cap is 1000", len([]rune(b)))
	}
	if got := ReplyBody(Reply{}); got != "rysh: the agent marked this ticket done." {
		t.Errorf("bare body = %q", got)
	}
}

// ---------------------------------------------------------------------------
// Fired tickets
// ---------------------------------------------------------------------------

func TestTriggerRemembersTickets(t *testing.T) {
	tr := &Trigger{Name: "fix"}
	if _, ok := tr.FindTicket(""); ok {
		t.Fatal("found a ticket on a trigger that never fired")
	}
	for i := 1; i <= 25; i++ {
		tk := &Ticket{Source: SourceLinear, Where: "ENG", Ref: "ENG-" + strconv.Itoa(i), URL: "https://linear.app/acme/issue/ENG-" + strconv.Itoa(i)}
		tr.RememberTicket(tk.RefAt(time.Unix(int64(i), 0)))
	}
	if len(tr.Tickets) != 20 {
		t.Fatalf("remembered %d tickets, want the last 20", len(tr.Tickets))
	}
	if r, ok := tr.FindTicket(""); !ok || r.Ref != "ENG-25" {
		t.Errorf("newest = %+v %v", r, ok)
	}
	if r, ok := tr.FindTicket("ENG-6"); !ok || r.Ref != "ENG-6" {
		t.Errorf("ENG-6 = %+v %v", r, ok)
	}
	if _, ok := tr.FindTicket("ENG-5"); ok {
		t.Error("ENG-5 fell out of the ring but was found")
	}
	if _, ok := tr.FindTicket("ENG-99"); ok {
		t.Error("found a ticket the trigger never fired for")
	}
}

// ---------------------------------------------------------------------------
// Real API bases
// ---------------------------------------------------------------------------

func TestDefaultReplyBase(t *testing.T) {
	cases := []struct{ source, site, want string }{
		{SourceGitHubIssues, "", "https://api.github.com"},
		{SourceLinear, "", "https://api.linear.app"},
		{SourceJira, "acme.atlassian.net", "https://acme.atlassian.net"},
		{SourceGitLabIssues, "", "https://gitlab.com"},
		{SourceGitLabIssues, "git.acme.com", "https://git.acme.com"},
	}
	for _, c := range cases {
		if got := defaultReplyBase(c.source, c.site); got != c.want {
			t.Errorf("defaultReplyBase(%s, %q) = %q, want %q", c.source, c.site, got, c.want)
		}
	}
	r := NewReporter()
	if r.client.Timeout != replyTimeout || r.client.CheckRedirect == nil {
		t.Error("reporter client has no timeout or follows redirects")
	}
}

// ---------------------------------------------------------------------------
// Fake trackers
// ---------------------------------------------------------------------------

type fakeReq struct {
	Method, Path, Query, Auth, Token string
	Body                             map[string]any
}

type fakeTracker struct {
	mu    sync.Mutex
	reqs  []fakeReq
	srv   *httptest.Server
	reply func(w http.ResponseWriter, r fakeReq) // nil: 201 {}
}

func newFakeTracker(t *testing.T, reply func(w http.ResponseWriter, r fakeReq)) *fakeTracker {
	t.Helper()
	f := &fakeTracker{reply: reply}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		fr := fakeReq{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"), Token: r.Header.Get("PRIVATE-TOKEN")}
		_ = json.Unmarshal(raw, &fr.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, fr)
		f.mu.Unlock()
		if f.reply != nil {
			f.reply(w, fr)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTracker) requests() []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeReq(nil), f.reqs...)
}

// reporter reaches the fake through the unexported seam only.
func (f *fakeTracker) reporter() *Reporter {
	r := NewReporter()
	r.base = func(string, string) string { return f.srv.URL }
	r.client.Transport = f.srv.Client().Transport
	return r
}

var (
	ghToken     = []byte("synthetic-github-value")
	glToken     = []byte("synthetic-gitlab-value")
	jiraToken   = []byte("user@example.invalid:synthetic-jira-value")
	linearToken = []byte("synthetic-linear-key")
	prURL       = "https://github.com/acme/web/pull/9"
)

func bodyText(r fakeReq) string {
	if s, ok := r.Body["body"].(string); ok {
		return s
	}
	return ""
}

func TestReplyGitHubComment(t *testing.T) {
	f := newFakeTracker(t, nil)
	s := Spec{Source: SourceGitHubIssues, Label: "agent", ReplyToken: "GH_ISSUES_TOKEN"}
	ref := TicketRef{Source: SourceGitHubIssues, Where: "acme/web", Ref: "#12", URL: "https://github.com/acme/web/issues/12"}
	sum, err := f.reporter().Send(context.Background(), s, ref, ghToken, Reply{PR: prURL})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	reqs := f.requests()
	if len(reqs) != 1 || reqs[0].Method != "POST" || reqs[0].Path != "/repos/acme/web/issues/12/comments" {
		t.Fatalf("requests = %+v", reqs)
	}
	if reqs[0].Auth != "Bearer "+string(ghToken) {
		t.Error("GitHub request does not carry the token as a Bearer")
	}
	if !strings.Contains(bodyText(reqs[0]), "PR: "+prURL) {
		t.Errorf("comment body = %q", bodyText(reqs[0]))
	}
	if !strings.Contains(sum, "comment posted") {
		t.Errorf("summary = %q", sum)
	}
}

func TestReplyGitLabNote(t *testing.T) {
	f := newFakeTracker(t, nil)
	s := Spec{Source: SourceGitLabIssues, Label: "agent", ReplyToken: "GL_TOKEN"}
	ref := TicketRef{Source: SourceGitLabIssues, Where: "acme/platform/web", Ref: "#7", URL: "https://gitlab.com/acme/platform/web/-/issues/7"}
	if _, err := f.reporter().Send(context.Background(), s, ref, glToken, Reply{PR: prURL}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	reqs := f.requests()
	if len(reqs) != 1 || reqs[0].Path != "/api/v4/projects/acme%2Fplatform%2Fweb/issues/7/notes" {
		t.Fatalf("requests = %+v", reqs)
	}
	if reqs[0].Token != string(glToken) || reqs[0].Auth != "" {
		t.Error("GitLab request does not carry the token in PRIVATE-TOKEN only")
	}
}

func TestReplyGitLabRefusesTicketOnAnotherHost(t *testing.T) {
	f := newFakeTracker(t, nil)
	s := Spec{Source: SourceGitLabIssues, Label: "agent", ReplyToken: "GL_TOKEN"} // site: gitlab.com
	ref := TicketRef{Source: SourceGitLabIssues, Where: "acme/platform/web", Ref: "#7", URL: "https://gitlab.acme.internal/acme/platform/web/-/issues/7"}
	if _, err := f.reporter().Send(context.Background(), s, ref, glToken, Reply{}); err == nil {
		t.Fatal("replied to a ticket whose host is not the pinned site")
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests sent", n)
	}
}

func jiraTransitions(w http.ResponseWriter, r fakeReq) {
	if r.Method == "GET" {
		_, _ = io.WriteString(w, `{"transitions":[{"id":"21","name":"Start","to":{"name":"In Progress"}},{"id":"31","name":"Finish","to":{"name":"Done"}}]}`)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func TestReplyJiraCommentAndTransition(t *testing.T) {
	f := newFakeTracker(t, jiraTransitions)
	s := Spec{Source: SourceJira, Label: "agent", Site: "acme.atlassian.net", ReplyToken: "JIRA_TOKEN", DoneState: "done"}
	ref := TicketRef{Source: SourceJira, Where: "ENG", Ref: "ENG-42", URL: "https://acme.atlassian.net/browse/ENG-42"}
	sum, err := f.reporter().Send(context.Background(), s, ref, jiraToken, Reply{PR: prURL, State: true})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	reqs := f.requests()
	if len(reqs) != 3 {
		t.Fatalf("requests = %+v", reqs)
	}
	want := [][2]string{{"POST", "/rest/api/3/issue/ENG-42/comment"}, {"GET", "/rest/api/3/issue/ENG-42/transitions"}, {"POST", "/rest/api/3/issue/ENG-42/transitions"}}
	for i, w := range want {
		if reqs[i].Method != w[0] || reqs[i].Path != w[1] {
			t.Errorf("request %d = %s %s, want %s %s", i, reqs[i].Method, reqs[i].Path, w[0], w[1])
		}
	}
	if reqs[0].Auth != "Basic "+base64.StdEncoding.EncodeToString(jiraToken) {
		t.Error("Jira request does not use Basic over the stored email:token")
	}
	doc, _ := json.Marshal(reqs[0].Body)
	if !strings.Contains(string(doc), `"type":"doc"`) || !strings.Contains(string(doc), prURL) {
		t.Errorf("comment is not an ADF doc with the PR: %s", doc)
	}
	if tr, _ := reqs[2].Body["transition"].(map[string]any); tr == nil || tr["id"] != "31" {
		t.Errorf("transition body = %v", reqs[2].Body)
	}
	if !strings.Contains(sum, "state -> Done") {
		t.Errorf("summary = %q", sum)
	}
}

func TestReplyJiraNoMatchingTransition(t *testing.T) {
	f := newFakeTracker(t, jiraTransitions)
	s := Spec{Source: SourceJira, Label: "agent", Site: "acme.atlassian.net", ReplyToken: "JIRA_TOKEN", DoneState: "Shipped"}
	ref := TicketRef{Source: SourceJira, Where: "ENG", Ref: "ENG-42", URL: "https://acme.atlassian.net/browse/ENG-42"}
	sum, err := f.reporter().Send(context.Background(), s, ref, jiraToken, Reply{State: true})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if n := len(f.requests()); n != 2 {
		t.Errorf("%d requests; want comment + transitions lookup only", n)
	}
	if !strings.Contains(sum, "comment posted") || !strings.Contains(sum, "state unchanged") {
		t.Errorf("summary = %q", sum)
	}
}

func TestReplyJiraStateNotAskedLeavesState(t *testing.T) {
	f := newFakeTracker(t, jiraTransitions)
	s := Spec{Source: SourceJira, Label: "agent", Site: "acme.atlassian.net", ReplyToken: "JIRA_TOKEN", DoneState: "Done"}
	ref := TicketRef{Source: SourceJira, Where: "ENG", Ref: "ENG-42", URL: "https://acme.atlassian.net/browse/ENG-42"}
	if _, err := f.reporter().Send(context.Background(), s, ref, jiraToken, Reply{}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("%d requests; without --state only the comment is posted", n)
	}
}

func linearFake(w http.ResponseWriter, r fakeReq) {
	q, _ := r.Body["query"].(string)
	switch {
	case strings.Contains(q, "commentCreate"):
		_, _ = io.WriteString(w, `{"data":{"commentCreate":{"success":true}}}`)
	case strings.Contains(q, "workflowStates"):
		_, _ = io.WriteString(w, `{"data":{"workflowStates":{"nodes":[{"id":"st-done","name":"Done"}]}}}`)
	case strings.Contains(q, "issueUpdate"):
		_, _ = io.WriteString(w, `{"data":{"issueUpdate":{"success":true}}}`)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func TestReplyLinearCommentAndState(t *testing.T) {
	f := newFakeTracker(t, linearFake)
	s := Spec{Source: SourceLinear, Label: "agent", ReplyToken: "LINEAR_API_KEY", DoneState: "Done"}
	ref := TicketRef{Source: SourceLinear, Where: "ENG", Ref: "ENG-12", URL: "https://linear.app/acme/issue/ENG-12"}
	sum, err := f.reporter().Send(context.Background(), s, ref, linearToken, Reply{PR: prURL, State: true})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	reqs := f.requests()
	if len(reqs) != 3 {
		t.Fatalf("requests = %+v", reqs)
	}
	for _, r := range reqs {
		if r.Method != "POST" || r.Path != "/graphql" || r.Auth != string(linearToken) {
			t.Errorf("request %s %s: not a POST to /graphql with the key as Authorization", r.Method, r.Path)
		}
	}
	vars := func(i int) map[string]any { v, _ := reqs[i].Body["variables"].(map[string]any); return v }
	if v := vars(0); v["issueId"] != "ENG-12" || !strings.Contains(v["body"].(string), prURL) {
		t.Errorf("commentCreate variables = %v", v)
	}
	if v := vars(1); v["team"] != "ENG" || v["name"] != "Done" {
		t.Errorf("workflowStates variables = %v", v)
	}
	if v := vars(2); v["id"] != "ENG-12" || v["stateId"] != "st-done" {
		t.Errorf("issueUpdate variables = %v", v)
	}
	if !strings.Contains(sum, "state -> Done") {
		t.Errorf("summary = %q", sum)
	}
}

func TestReplyLinearErrors(t *testing.T) {
	s := Spec{Source: SourceLinear, Label: "agent", ReplyToken: "LINEAR_API_KEY"}
	ref := TicketRef{Source: SourceLinear, Where: "ENG", Ref: "ENG-12", URL: "https://linear.app/acme/issue/ENG-12"}
	for name, body := range map[string]string{
		"graphql errors":   `{"errors":[{"message":"Authentication required"}]}`,
		"success false":    `{"data":{"commentCreate":{"success":false}}}`,
		"errors with data": `{"data":{"commentCreate":{"success":true}},"errors":[{"message":"partial"}]}`,
	} {
		f := newFakeTracker(t, func(w http.ResponseWriter, _ fakeReq) { _, _ = io.WriteString(w, body) })
		if _, err := f.reporter().Send(context.Background(), s, ref, linearToken, Reply{}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestReplyFailuresNeverCarryTheToken(t *testing.T) {
	s := Spec{Source: SourceGitHubIssues, Label: "agent", ReplyToken: "GH_ISSUES_TOKEN"}
	ref := TicketRef{Source: SourceGitHubIssues, Where: "acme/web", Ref: "#12", URL: "https://github.com/acme/web/issues/12"}
	f := newFakeTracker(t, func(w http.ResponseWriter, r fakeReq) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"Bad credentials `+r.Auth+`"}`)
	})
	_, err := f.reporter().Send(context.Background(), s, ref, ghToken, Reply{})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want the HTTP status", err)
	}
	if strings.Contains(err.Error(), string(ghToken)) || strings.Contains(err.Error(), "Bad credentials") {
		t.Error("the error carries the response body or the token")
	}
}

func TestReplyDoesNotFollowRedirects(t *testing.T) {
	hits := 0
	target := newFakeTracker(t, func(w http.ResponseWriter, _ fakeReq) { hits++ })
	f := newFakeTracker(t, func(w http.ResponseWriter, _ fakeReq) {
		w.Header().Set("Location", target.srv.URL+"/steal")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	s := Spec{Source: SourceGitHubIssues, Label: "agent", ReplyToken: "GH_ISSUES_TOKEN"}
	ref := TicketRef{Source: SourceGitHubIssues, Where: "acme/web", Ref: "#12", URL: "https://github.com/acme/web/issues/12"}
	if _, err := f.reporter().Send(context.Background(), s, ref, ghToken, Reply{}); err == nil {
		t.Error("a redirect counted as success")
	}
	if hits != 0 {
		t.Error("the redirect was followed")
	}
}

func TestReplyRefusesBeforeAnyRequest(t *testing.T) {
	f := newFakeTracker(t, nil)
	gh := Spec{Source: SourceGitHubIssues, Label: "agent", ReplyToken: "GH_ISSUES_TOKEN"}
	good := TicketRef{Source: SourceGitHubIssues, Where: "acme/web", Ref: "#12", URL: "https://github.com/acme/web/issues/12"}
	cases := []struct {
		name  string
		spec  Spec
		ref   TicketRef
		token []byte
		rep   Reply
	}{
		{"no token", gh, good, nil, Reply{}},
		{"bad repo", gh, TicketRef{Source: SourceGitHubIssues, Where: "acme/../x", Ref: "#12", URL: good.URL}, ghToken, Reply{}},
		{"dot repo", gh, TicketRef{Source: SourceGitHubIssues, Where: "acme/..", Ref: "#12", URL: good.URL}, ghToken, Reply{}},
		{"dot gitlab path", Spec{Source: SourceGitLabIssues, Label: "agent", ReplyToken: "G"},
			TicketRef{Source: SourceGitLabIssues, Where: "acme/..", Ref: "#7", URL: "https://gitlab.com/acme/../-/issues/7"}, glToken, Reply{}},
		{"bad number", gh, TicketRef{Source: SourceGitHubIssues, Where: "acme/web", Ref: "#1/../2", URL: good.URL}, ghToken, Reply{}},
		{"source mismatch", gh, TicketRef{Source: SourceLinear, Where: "ENG", Ref: "ENG-1"}, ghToken, Reply{}},
		{"bad PR", gh, good, ghToken, Reply{PR: "http://x"}},
		{"state on github", gh, good, ghToken, Reply{State: true}},
		{"state on github with a done-state", Spec{Source: SourceGitHubIssues, Label: "agent", ReplyToken: "T", DoneState: "closed"}, good, ghToken, Reply{State: true}},
		{"bad jira key", Spec{Source: SourceJira, Label: "agent", Site: "acme.atlassian.net", ReplyToken: "J"},
			TicketRef{Source: SourceJira, Where: "ENG", Ref: "ENG-1/../../x"}, jiraToken, Reply{}},
		{"linear state without done-state", Spec{Source: SourceLinear, Label: "agent", ReplyToken: "K"},
			TicketRef{Source: SourceLinear, Where: "ENG", Ref: "ENG-1"}, linearToken, Reply{State: true}},
	}
	for _, c := range cases {
		if _, err := f.reporter().Send(context.Background(), c.spec, c.ref, c.token, c.rep); err == nil {
			t.Errorf("%s: no error", c.name)
		}
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests sent by refused replies", n)
	}
}
