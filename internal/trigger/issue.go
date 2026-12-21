// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	issueTitleMax = 256
	issueBodyMax  = 8000
	issueHead     = "rysh: an agent filed this issue."
)

// Issue is what ##trigger issue files (ISSUE-FILE): a new issue in the repo or
// team the trigger is pinned to.
type Issue struct {
	Title string
	Body  string
}

// FiledIssue is the new issue: its ref ("#7", "ENG-42") and https link (empty
// when the tracker's answer held no safe one).
type FiledIssue struct {
	Ref string
	URL string
}

// IssueBody is the issue text: a fixed first line, then the body with its
// line breaks kept, control and format characters made spaces, capped at
// issueBodyMax bytes.
func IssueBody(body string) string {
	body = strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, body)
	body = strings.TrimSpace(body)
	if len(body) > issueBodyMax { // bytes: cut on a rune boundary, room for the ellipsis
		cut := issueBodyMax - len("…")
		for cut > 0 && !utf8.RuneStart(body[cut]) {
			cut--
		}
		body = body[:cut] + "…"
	}
	if body == "" {
		return issueHead
	}
	return issueHead + "\n" + body
}

// CheckIssue refuses an issue that cannot be filed, before any token is read.
// The trigger must be pinned: a GitHub trigger to one --repo, a Linear one to
// one --team; that is the only place it files. A trigger that fires on new
// issues with no label or assignee filter is refused, or the filed issue
// would start an agent again.
func CheckIssue(s Spec, is Issue) error {
	switch s.Source {
	case SourceGitHubIssues:
		if !repoPattern.MatchString(s.Repo) || !noDotSegments(s.Repo) {
			return errors.New("the trigger files only in the repo it is pinned to: add it again with --repo <owner/name>")
		}
	case SourceLinear:
		if !teamPattern.MatchString(s.Team) {
			return errors.New("the trigger files only in the team it is pinned to: add it again with --team <KEY>")
		}
	default:
		return fmt.Errorf("##trigger issue files on GitHub and Linear only, not %s", s.Source)
	}
	if s.ReplyToken == "" {
		return errors.New("the trigger has no write token: add it again with --reply-token <##secret NAME>")
	}
	title := clean(is.Title, 4*issueTitleMax)
	if title == "" {
		return errors.New("--title is empty")
	}
	if utf8.RuneCountInString(title) > issueTitleMax {
		return fmt.Errorf("--title is longer than %d characters", issueTitleMax)
	}
	if s.Label == "" && s.Assignee == "" && (slices.Contains(s.Actions(), "opened") || slices.Contains(s.Actions(), "reopened") || slices.Contains(s.Actions(), "create")) {
		return errors.New("the trigger fires on every new issue (no --label or --assignee), so the filed issue would fire it again")
	}
	return nil
}

// File files the issue in the trigger's pinned repo or team. Errors carry the
// step and the HTTP status only: never an answer body, a header or the token.
func (r *Reporter) File(ctx context.Context, s Spec, token []byte, is Issue) (FiledIssue, error) {
	if len(token) == 0 {
		return FiledIssue{}, errors.New("the write token is empty")
	}
	if err := CheckIssue(s, is); err != nil {
		return FiledIssue{}, err
	}
	title, body := clean(is.Title, issueTitleMax), IssueBody(is.Body)
	if s.Source == SourceLinear {
		return r.fileLinear(ctx, s, token, title, body)
	}
	var ans struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	hdr := map[string]string{
		"Authorization":        "Bearer " + string(token),
		"Accept":               "application/vnd.github+json",
		"X-GitHub-Api-Version": "2022-11-28",
	}
	u := r.base(SourceGitHubIssues, "") + "/repos/" + s.Repo + "/issues"
	if err := r.do(ctx, "issue", http.MethodPost, u, hdr, map[string]string{"title": title, "body": body}, &ans); err != nil {
		return FiledIssue{}, err
	}
	if ans.Number <= 0 {
		return FiledIssue{}, errors.New("issue: GitHub answered without an issue number")
	}
	return FiledIssue{Ref: "#" + strconv.Itoa(ans.Number), URL: safeLink(ans.HTMLURL)}, nil
}

const (
	linearTeam        = `query($key: String!) { teams(filter: {key: {eq: $key}}) { nodes { id } } }`
	linearIssueCreate = `mutation($teamId: String!, $title: String!, $description: String) { issueCreate(input: {teamId: $teamId, title: $title, description: $description}) { success issue { identifier url } } }`
)

func (r *Reporter) fileLinear(ctx context.Context, s Spec, token []byte, title, body string) (FiledIssue, error) {
	var team struct {
		Teams struct {
			Nodes []struct{ ID string } `json:"nodes"`
		} `json:"teams"`
	}
	if err := r.linearGQL(ctx, token, "team", linearTeam, map[string]any{"key": s.Team}, &team); err != nil {
		return FiledIssue{}, err
	}
	if len(team.Teams.Nodes) == 0 || team.Teams.Nodes[0].ID == "" {
		return FiledIssue{}, fmt.Errorf("no Linear team with key %s for this token", s.Team)
	}
	var c struct {
		IssueCreate struct {
			Success bool
			Issue   struct{ Identifier, URL string }
		} `json:"issueCreate"`
	}
	vars := map[string]any{"teamId": team.Teams.Nodes[0].ID, "title": title, "description": body}
	if err := r.linearGQL(ctx, token, "issue", linearIssueCreate, vars, &c); err != nil {
		return FiledIssue{}, err
	}
	if !c.IssueCreate.Success || !linearIDPattern.MatchString(c.IssueCreate.Issue.Identifier) {
		return FiledIssue{}, errors.New("issue: Linear did not accept it")
	}
	return FiledIssue{Ref: c.IssueCreate.Issue.Identifier, URL: safeLink(c.IssueCreate.Issue.URL)}, nil
}

// linearGQL is one GraphQL call; errors name the step only.
func (r *Reporter) linearGQL(ctx context.Context, token []byte, step, query string, vars map[string]any, out any) error {
	var ans struct {
		Data   json.RawMessage `json:"data"`
		Errors []any           `json:"errors"`
	}
	if err := r.do(ctx, step, http.MethodPost, r.base(SourceLinear, "")+"/graphql", map[string]string{"Authorization": string(token)},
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

// safeLink keeps a tracker's link only if it is a plain https URL.
func safeLink(u string) string {
	if ValidatePR(u) != nil {
		return ""
	}
	return u
}

// IssueWhere is the repo or team the trigger files in ("" when not pinned).
func (s Spec) IssueWhere() string {
	if s.Source == SourceLinear {
		return s.Team
	}
	if s.Source == SourceGitHubIssues {
		return s.Repo
	}
	return ""
}

// CanFileIssues reports whether ##trigger issue accepts this trigger.
func (s Spec) CanFileIssues() bool {
	return CheckIssue(s, Issue{Title: "t"}) == nil
}
