// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// replyTimeout bounds one request to a tracker.
	replyTimeout = 10 * time.Second
	// replyAnswerCap bounds how much of a tracker's answer is read.
	replyAnswerCap = 64 << 10
	// ticketsKept is how many fired tickets a trigger remembers.
	ticketsKept  = 20
	replyNoteMax = 1000
	prURLMax     = 300
	doneStateMax = 50
	replyHead    = "rysh: the agent marked this ticket done."
	progressHead = "rysh: progress from the agent working on this ticket."
	startHead    = "rysh: an agent started on this ticket."
	// gitlabDefaultSite is where GitLab replies go when the trigger has no --site.
	gitlabDefaultSite = "gitlab.com"
)

var (
	tokenNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	issueNumPattern  = regexp.MustCompile(`^#[1-9][0-9]{0,9}$`)
)

// TicketRef is a fired ticket a reply may answer: the sanitised fields only.
type TicketRef struct {
	Source string    `json:"source"`
	Where  string    `json:"where"`
	Ref    string    `json:"ref"`
	URL    string    `json:"url"`
	At     time.Time `json:"at"`
}

// RefAt is the ticket as its trigger remembers it.
func (t *Ticket) RefAt(at time.Time) TicketRef {
	return TicketRef{Source: t.Source, Where: t.Where, Ref: t.Ref, URL: t.URL, At: at.UTC()}
}

// RememberTicket keeps the last tickets the trigger fired for, newest last.
func (t *Trigger) RememberTicket(r TicketRef) {
	t.Tickets = append(t.Tickets, r)
	if n := len(t.Tickets); n > ticketsKept {
		t.Tickets = slices.Clone(t.Tickets[n-ticketsKept:])
	}
}

// FindTicket returns a fired ticket by ref ("#12", "ENG-42"), or the newest
// for "". A reply only ever answers a ticket the trigger fired for.
func (t *Trigger) FindTicket(ref string) (TicketRef, bool) {
	for i := len(t.Tickets) - 1; i >= 0; i-- {
		if ref == "" || strings.EqualFold(t.Tickets[i].Ref, ref) {
			return t.Tickets[i], true
		}
	}
	return TicketRef{}, false
}

// Reply kinds: ##trigger done, ##trigger progress, and the --ack note on fire.
const (
	KindDone     = ""
	KindProgress = "progress"
	KindStart    = "start"
)

// Reply is what ##trigger done or progress posts on the ticket.
type Reply struct {
	Kind  string // KindDone, KindProgress or KindStart
	PR    string // https link to the change, optional
	Note  string // free text, cleaned and capped
	State bool   // move the ticket to the trigger's --done-state (done only)
}

// ValidatePR accepts an https link of at most 300 printable, space-free
// characters with no user part.
func ValidatePR(u string) error {
	if len(u) > prURLMax || strings.IndexFunc(u, func(r rune) bool { return unsafeRune(r) || unicode.IsSpace(r) }) >= 0 {
		return fmt.Errorf("--pr must be at most %d printable characters with no spaces", prURLMax)
	}
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "https" || p.Host == "" || p.User != nil {
		return errors.New("--pr must be an https:// link")
	}
	return nil
}

// ReplyBody is the comment: a fixed first line per kind, the PR link, the note.
func ReplyBody(r Reply) string {
	head := replyHead
	switch r.Kind {
	case KindProgress:
		head = progressHead
	case KindStart:
		head = startHead
	}
	lines := []string{head}
	if r.PR != "" {
		lines = append(lines, "PR: "+r.PR)
	}
	if note := clean(r.Note, replyNoteMax); note != "" {
		lines = append(lines, note)
	}
	return strings.Join(lines, "\n")
}

// Reporter posts replies to the trackers, on pinned hosts only.
type Reporter struct {
	client *http.Client
	// base is the API root per source; tests point it at a local fake.
	base func(source, site string) string
}

// NewReporter returns a reporter on the real API hosts: no redirects, no
// environment proxy, a timeout per request.
func NewReporter() *Reporter {
	// Its own transport with no proxy: the default one reads HTTPS_PROXY from
	// the environment, and the write token goes to the pinned host only.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	return &Reporter{
		client: &http.Client{
			Transport:     tr,
			Timeout:       replyTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		base: defaultReplyBase,
	}
}

func gitlabSite(site string) string {
	if site == "" {
		return gitlabDefaultSite
	}
	return site
}

// defaultReplyBase is each tracker's API root. Jira and GitLab come from the
// trigger's --site, never from a delivery.
func defaultReplyBase(source, site string) string {
	switch source {
	case SourceGitHubIssues:
		return "https://api.github.com"
	case SourceLinear:
		return "https://api.linear.app"
	case SourceJira:
		return "https://" + strings.ToLower(site)
	case SourceGitLabIssues:
		return "https://" + strings.ToLower(gitlabSite(site))
	case SourceForgejoIssues:
		return "https://" + strings.ToLower(site)
	case SourceAzureDevOps:
		return "https://" + strings.ToLower(azureSite(site))
	}
	return ""
}

// Send posts the reply on the ticket and, when asked, moves its state. It
// returns a one-line summary. Errors carry the step and the HTTP status only:
// never an answer body, a header or the token.
func (r *Reporter) Send(ctx context.Context, s Spec, ref TicketRef, token []byte, rep Reply) (string, error) {
	if len(token) == 0 {
		return "", errors.New("the reply token is empty")
	}
	if err := CheckReply(s, ref, rep); err != nil {
		return "", err
	}
	body := ReplyBody(rep)
	switch s.Source {
	case SourceGitHubIssues:
		return r.github(ctx, ref, token, body)
	case SourceGitLabIssues:
		return r.gitlab(ctx, s, ref, token, body)
	case SourceForgejoIssues:
		return r.forgejo(ctx, s, ref, token, body)
	case SourceAzureDevOps:
		return r.azure(ctx, s, ref, token, body)
	case SourceJira:
		return r.jira(ctx, s, ref, token, body, rep.State)
	case SourceLinear:
		return r.linear(ctx, s, ref, token, body, rep.State)
	}
	return "", fmt.Errorf("unknown source %q", s.Source)
}

// CheckReply refuses a reply that cannot be sent, before any token is read.
func CheckReply(s Spec, ref TicketRef, rep Reply) error {
	if ref.Source != s.Source {
		return fmt.Errorf("ticket is from %s, the trigger is %s", ref.Source, s.Source)
	}
	switch rep.Kind {
	case KindDone:
	case KindProgress, KindStart:
		if rep.State {
			return errors.New("--state is for ##trigger done only; progress never moves the ticket")
		}
	default:
		return fmt.Errorf("unknown reply kind %q", rep.Kind)
	}
	if rep.PR != "" {
		if err := ValidatePR(rep.PR); err != nil {
			return err
		}
	}
	if rep.State {
		if s.Source != SourceLinear && s.Source != SourceJira {
			return fmt.Errorf("--state moves Linear and Jira tickets only; on %s a PR that says \"Fixes #n\" closes the issue", s.Source)
		}
		if s.DoneState == "" {
			return errors.New("--state needs the trigger's --done-state")
		}
	}
	return nil
}

const commentPosted = "comment posted"

// noDotSegments refuses "." and ".." path segments, which the name patterns allow.
func noDotSegments(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func (r *Reporter) github(ctx context.Context, ref TicketRef, token []byte, body string) (string, error) {
	if !repoPattern.MatchString(ref.Where) || !noDotSegments(ref.Where) || !issueNumPattern.MatchString(ref.Ref) {
		return "", errors.New("stored GitHub ticket is malformed")
	}
	u := r.base(SourceGitHubIssues, "") + "/repos/" + ref.Where + "/issues/" + ref.Ref[1:] + "/comments"
	hdr := map[string]string{
		"Authorization":        "Bearer " + string(token),
		"Accept":               "application/vnd.github+json",
		"X-GitHub-Api-Version": "2022-11-28",
	}
	if err := r.do(ctx, "comment", http.MethodPost, u, hdr, map[string]string{"body": body}, nil); err != nil {
		return "", err
	}
	return commentPosted, nil
}

func (r *Reporter) gitlab(ctx context.Context, s Spec, ref TicketRef, token []byte, body string) (string, error) {
	if !validGitLabPath(ref.Where) || !noDotSegments(ref.Where) || !issueNumPattern.MatchString(ref.Ref) {
		return "", errors.New("stored GitLab ticket is malformed")
	}
	site := gitlabSite(s.Site)
	if t, err := url.Parse(ref.URL); err != nil || !strings.EqualFold(t.Host, site) {
		return "", fmt.Errorf("the ticket is not on %s; add the trigger with --site <its host> to reply there", site)
	}
	u := r.base(SourceGitLabIssues, s.Site) + "/api/v4/projects/" + url.PathEscape(ref.Where) + "/issues/" + ref.Ref[1:] + "/notes"
	if err := r.do(ctx, "comment", http.MethodPost, u, map[string]string{"PRIVATE-TOKEN": string(token)}, map[string]string{"body": body}, nil); err != nil {
		return "", err
	}
	return commentPosted, nil
}

// adfText is a plain-text Atlassian Document Format body, one paragraph per line.
func adfText(text string) map[string]any {
	var paras []any
	for _, l := range strings.Split(text, "\n") {
		paras = append(paras, map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": l}}})
	}
	return map[string]any{"type": "doc", "version": 1, "content": paras}
}

func (r *Reporter) jira(ctx context.Context, s Spec, ref TicketRef, token []byte, body string, state bool) (string, error) {
	if !jiraKeyPattern.MatchString(ref.Ref) || !hostPattern.MatchString(s.Site) {
		return "", errors.New("stored Jira ticket is malformed")
	}
	issue := r.base(SourceJira, s.Site) + "/rest/api/3/issue/" + ref.Ref
	hdr := map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString(token)}
	if err := r.do(ctx, "comment", http.MethodPost, issue+"/comment", hdr, map[string]any{"body": adfText(body)}, nil); err != nil {
		return "", err
	}
	if !state {
		return commentPosted, nil
	}
	var list struct {
		Transitions []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			To   struct {
				Name string `json:"name"`
			} `json:"to"`
		} `json:"transitions"`
	}
	if err := r.do(ctx, "transitions", http.MethodGet, issue+"/transitions", hdr, nil, &list); err != nil {
		return commentPosted, err
	}
	for _, tr := range list.Transitions {
		if strings.EqualFold(tr.To.Name, s.DoneState) || strings.EqualFold(tr.Name, s.DoneState) {
			if err := r.do(ctx, "transition", http.MethodPost, issue+"/transitions", hdr,
				map[string]any{"transition": map[string]string{"id": tr.ID}}, nil); err != nil {
				return commentPosted, err
			}
			return commentPosted + " · state -> " + clean(cmp(tr.To.Name, tr.Name), doneStateMax), nil
		}
	}
	return commentPosted + " · state unchanged: no transition to " + strconv.Quote(s.DoneState), nil
}

func cmp(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

const (
	linearComment = `mutation($issueId: String!, $body: String!) { commentCreate(input: {issueId: $issueId, body: $body}) { success } }`
	linearStates  = `query($team: String!, $name: String!) { workflowStates(filter: {team: {key: {eq: $team}}, name: {eqIgnoreCase: $name}}) { nodes { id name } } }`
	linearUpdate  = `mutation($id: String!, $stateId: String!) { issueUpdate(id: $id, input: {stateId: $stateId}) { success } }`
)

func (r *Reporter) linear(ctx context.Context, s Spec, ref TicketRef, token []byte, body string, state bool) (string, error) {
	if !linearIDPattern.MatchString(ref.Ref) || !teamPattern.MatchString(ref.Where) {
		return "", errors.New("stored Linear ticket is malformed")
	}
	gql := func(step, query string, vars map[string]any, out any) error {
		var ans struct {
			Data   json.RawMessage `json:"data"`
			Errors []any           `json:"errors"`
		}
		u := r.base(SourceLinear, "") + "/graphql"
		if err := r.do(ctx, step, http.MethodPost, u, map[string]string{"Authorization": string(token)},
			map[string]any{"query": query, "variables": vars}, &ans); err != nil {
			return err
		}
		if len(ans.Errors) > 0 || len(ans.Data) == 0 {
			return fmt.Errorf("%s: GraphQL error", step)
		}
		if err := json.Unmarshal(ans.Data, out); err != nil {
			return fmt.Errorf("%s: unreadable answer", step)
		}
		return nil
	}
	var c struct {
		CommentCreate struct{ Success bool } `json:"commentCreate"`
	}
	if err := gql("comment", linearComment, map[string]any{"issueId": ref.Ref, "body": body}, &c); err != nil {
		return "", err
	}
	if !c.CommentCreate.Success {
		return "", errors.New("comment: Linear did not accept it")
	}
	if !state {
		return commentPosted, nil
	}
	var st struct {
		WorkflowStates struct {
			Nodes []struct{ ID, Name string } `json:"nodes"`
		} `json:"workflowStates"`
	}
	if err := gql("states", linearStates, map[string]any{"team": ref.Where, "name": s.DoneState}, &st); err != nil {
		return commentPosted, err
	}
	if len(st.WorkflowStates.Nodes) == 0 {
		return commentPosted + " · state unchanged: no state named " + strconv.Quote(s.DoneState), nil
	}
	n := st.WorkflowStates.Nodes[0]
	var u struct {
		IssueUpdate struct{ Success bool } `json:"issueUpdate"`
	}
	if err := gql("state", linearUpdate, map[string]any{"id": ref.Ref, "stateId": n.ID}, &u); err != nil {
		return commentPosted, err
	}
	if !u.IssueUpdate.Success {
		return commentPosted, errors.New("state: Linear did not accept it")
	}
	return commentPosted + " · state -> " + clean(n.Name, doneStateMax), nil
}

// do sends one JSON request and reads at most replyAnswerCap of the answer.
// Its errors name the step and the HTTP status, nothing from the answer.
func (r *Reporter) do(ctx context.Context, step, method, u string, hdr map[string]string, in, out any) error {
	return r.doCap(ctx, step, method, u, hdr, in, out, replyAnswerCap)
}

// doCap is do with its own answer cap.
func (r *Reporter) doCap(ctx context.Context, step, method, u string, hdr map[string]string, in, out any, answerCap int64) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("%s: cannot encode", step)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return fmt.Errorf("%s: bad request", step)
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: request failed", step)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, answerCap))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: HTTP %d", step, resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s: unreadable answer", step)
		}
	}
	return nil
}

// validReplySpec checks the G2c fields of a spec.
func validReplySpec(s Spec) error {
	if s.ReplyToken != "" && !tokenNamePattern.MatchString(s.ReplyToken) {
		return fmt.Errorf("--reply-token %q is not a ##secret name", s.ReplyToken)
	}
	if s.Ack && s.ReplyToken == "" {
		return errors.New("--ack needs --reply-token <##secret NAME>")
	}
	if s.DoneState == "" {
		return nil
	}
	if s.ReplyToken == "" {
		return errors.New("--done-state needs --reply-token <##secret NAME>")
	}
	if utf8.RuneCountInString(s.DoneState) > doneStateMax || strings.IndexFunc(s.DoneState, unsafeRune) >= 0 {
		return fmt.Errorf("--done-state must be at most %d printable characters", doneStateMax)
	}
	return nil
}
