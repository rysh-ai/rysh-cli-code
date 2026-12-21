// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// ISSUE-BROWSE: the open issues of a ticket trigger's repository or project,
// read with the trigger's --reply-token, and assign-to-rysh: assigning an
// issue to the trigger's --assignee, which the host's webhook then delivers
// to the trigger like any other assignment (TICKET-ASSIGN). Nothing here
// starts an agent by itself.

const (
	// issuesPerTrigger is how many open issues one list call asks for.
	issuesPerTrigger = 30
	// listAnswerCap bounds a list answer: issue lists carry the bodies.
	listAnswerCap = 4 << 20
)

// OpenIssue is one open issue of a ticket trigger's repository or project. The
// title and labels are cleaned like a fired ticket's: they are untrusted text.
type OpenIssue struct {
	Source    string   `json:"source"`
	Where     string   `json:"where"`
	Ref       string   `json:"ref"`
	URL       string   `json:"url"`
	Title     string   `json:"title"`
	Labels    []string `json:"labels,omitempty"`
	Assignees []string `json:"assignees,omitempty"`
}

func newIssue(source, where string, n int, u, title string, labels, assignees []string) OpenIssue {
	i := OpenIssue{Source: source, Where: where, Ref: "#" + strconv.Itoa(n), URL: u, Title: clean(title, maxTitleRunes)}
	for _, l := range labels {
		if c := clean(l, maxLabelRunes); c != "" && len(i.Labels) < maxLabels {
			i.Labels = append(i.Labels, c)
		}
	}
	for _, a := range assignees {
		if c := clean(a, 100); c != "" && len(i.Assignees) < maxLabels {
			i.Assignees = append(i.Assignees, c)
		}
	}
	return i
}

// listRepo is the repository or project a list reads, checked per source.
func listRepo(s Spec) (string, error) {
	switch s.Source {
	case SourceGitHubIssues, SourceForgejoIssues, SourceAzureDevOps:
		if !repoPattern.MatchString(s.Repo) || !noDotSegments(s.Repo) {
			return "", fmt.Errorf("%s: listing issues needs the trigger's --repo", s.Source)
		}
	case SourceGitLabIssues:
		if !validGitLabPath(s.Repo) || !noDotSegments(s.Repo) {
			return "", fmt.Errorf("%s: listing issues needs the trigger's --repo", s.Source)
		}
	default:
		return "", fmt.Errorf("%s: issue lists are for GitHub, GitLab, Forgejo and Azure DevOps", s.Source)
	}
	if s.Source == SourceForgejoIssues && !hostPattern.MatchString(s.Site) {
		return "", errors.New("forgejo-issues: the trigger has no --site")
	}
	return s.Repo, nil
}

// ListIssues reads the open issues of the trigger's repository or project.
// An issue whose link is not the repository's own on its host is left out.
func (r *Reporter) ListIssues(ctx context.Context, s Spec, token []byte) ([]OpenIssue, error) {
	repo, err := listRepo(s)
	if err != nil {
		return nil, err
	}
	if len(token) == 0 {
		return nil, errors.New("the trigger has no read token: add it again with --reply-token <##secret NAME>")
	}
	per := strconv.Itoa(issuesPerTrigger)
	type user struct {
		Login    string `json:"login"`
		Username string `json:"username"`
	}
	names := func(us []user) []string {
		var out []string
		for _, u := range us {
			out = append(out, u.Login+u.Username)
		}
		return out
	}
	var out []OpenIssue
	switch s.Source {
	case SourceGitHubIssues, SourceForgejoIssues:
		var list []struct {
			Number      int       `json:"number"`
			Title       string    `json:"title"`
			URL         string    `json:"html_url"`
			Labels      []ghLabel `json:"labels"`
			Assignees   []user    `json:"assignees"`
			PullRequest any       `json:"pull_request"`
		}
		u, hdr, web := r.base(SourceGitHubIssues, "")+"/repos/"+repo+"/issues?state=open&per_page="+per,
			map[string]string{"Authorization": "Bearer " + string(token), "Accept": "application/vnd.github+json"}, "https://github.com/"
		if s.Source == SourceForgejoIssues {
			u, hdr, web = r.base(SourceForgejoIssues, s.Site)+"/api/v1/repos/"+repo+"/issues?state=open&type=issues&limit="+per,
				map[string]string{"Authorization": "token " + string(token)}, "https://"+strings.ToLower(s.Site)+"/"
		}
		if err := r.doCap(ctx, "list", http.MethodGet, u, hdr, nil, &list, listAnswerCap); err != nil {
			return nil, err
		}
		for _, it := range list {
			if it.PullRequest != nil || it.Number <= 0 || !strings.EqualFold(it.URL, web+repo+"/issues/"+strconv.Itoa(it.Number)) {
				continue
			}
			var labels []string
			for _, l := range it.Labels {
				labels = append(labels, l.Name)
			}
			out = append(out, newIssue(s.Source, repo, it.Number, it.URL, it.Title, labels, names(it.Assignees)))
		}
	case SourceGitLabIssues:
		var list []struct {
			IID       int      `json:"iid"`
			Title     string   `json:"title"`
			URL       string   `json:"web_url"`
			Labels    []string `json:"labels"`
			Assignees []user   `json:"assignees"`
		}
		u := r.base(SourceGitLabIssues, s.Site) + "/api/v4/projects/" + url.PathEscape(repo) + "/issues?state=opened&per_page=" + per
		if err := r.doCap(ctx, "list", http.MethodGet, u, map[string]string{"PRIVATE-TOKEN": string(token)}, nil, &list, listAnswerCap); err != nil {
			return nil, err
		}
		web := "https://" + strings.ToLower(gitlabSite(s.Site)) + "/" + repo + "/-/issues/"
		for _, it := range list {
			if it.IID <= 0 || !strings.EqualFold(it.URL, web+strconv.Itoa(it.IID)) {
				continue
			}
			out = append(out, newIssue(s.Source, repo, it.IID, it.URL, it.Title, it.Labels, names(it.Assignees)))
		}
	case SourceAzureDevOps:
		return r.listAzure(ctx, s, token)
	}
	return out, nil
}

// azureOpenQuery is the WIQL for the open work items of the project.
const azureOpenQuery = "SELECT [System.Id] FROM WorkItems WHERE [System.TeamProject] = @project AND [System.State] NOT IN ('Closed', 'Done', 'Removed', 'Resolved') ORDER BY [System.ChangedDate] DESC"

func (r *Reporter) listAzure(ctx context.Context, s Spec, token []byte) ([]OpenIssue, error) {
	org, project, _ := strings.Cut(s.Repo, "/")
	base := r.base(SourceAzureDevOps, s.Site) + "/" + org
	hdr := map[string]string{"Authorization": azureBasic(token)}
	var q struct {
		WorkItems []struct {
			ID int `json:"id"`
		} `json:"workItems"`
	}
	u := base + "/" + url.PathEscape(project) + "/_apis/wit/wiql?api-version=7.1&$top=" + strconv.Itoa(issuesPerTrigger)
	if err := r.doCap(ctx, "query", http.MethodPost, u, hdr, map[string]string{"query": azureOpenQuery}, &q, listAnswerCap); err != nil {
		return nil, err
	}
	var ids []string
	for _, w := range q.WorkItems {
		if w.ID > 0 && len(ids) < issuesPerTrigger {
			ids = append(ids, strconv.Itoa(w.ID))
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var items struct {
		Value []struct {
			ID     int `json:"id"`
			Fields struct {
				Title    string `json:"System.Title"`
				Tags     string `json:"System.Tags"`
				Assigned *struct {
					UniqueName  string `json:"uniqueName"`
					DisplayName string `json:"displayName"`
				} `json:"System.AssignedTo"`
			} `json:"fields"`
		} `json:"value"`
	}
	u = base + "/_apis/wit/workitems?ids=" + strings.Join(ids, ",") + "&fields=System.Title,System.Tags,System.AssignedTo&api-version=7.1"
	if err := r.doCap(ctx, "items", http.MethodGet, u, hdr, nil, &items, listAnswerCap); err != nil {
		return nil, err
	}
	web := "https://" + strings.ToLower(azureSite(s.Site)) + "/" + org + "/" + url.PathEscape(project) + "/_workitems/edit/"
	var out []OpenIssue
	for _, it := range items.Value {
		if it.ID <= 0 || !slices.Contains(ids, strconv.Itoa(it.ID)) {
			continue
		}
		var who []string
		if a := it.Fields.Assigned; a != nil {
			who = append(who, cmpOr(a.UniqueName, a.DisplayName))
		}
		out = append(out, newIssue(s.Source, s.Repo, it.ID, web+strconv.Itoa(it.ID), it.Fields.Title, adoTags(it.Fields.Tags), who))
	}
	return out, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// CanAssign refuses an assign-to-rysh that cannot be sent, before any token
// is read: only GitHub and Forgejo triggers with --assignee start on an
// assignment, and ref must be an issue number.
func CanAssign(s Spec, ref string) error {
	if s.Source != SourceGitHubIssues && s.Source != SourceForgejoIssues {
		return fmt.Errorf("%s: assign-to-rysh is for GitHub and Forgejo triggers with --assignee", s.Source)
	}
	if s.Assignee == "" {
		return errors.New("the trigger starts on a label, not an assignment: add one with --assignee <login>")
	}
	if p := assigneePatterns[s.Source]; p == nil || !p.MatchString(s.Assignee) {
		return errors.New("the trigger's --assignee is malformed")
	}
	if !issueNumPattern.MatchString(ref) {
		return fmt.Errorf("%q is not an issue number like #12", ref)
	}
	_, err := listRepo(s)
	return err
}

// Assign assigns the issue to the trigger's --assignee. The host's webhook
// then fires the trigger; this call starts nothing itself.
func (r *Reporter) Assign(ctx context.Context, s Spec, ref string, token []byte) (string, error) {
	if err := CanAssign(s, ref); err != nil {
		return "", err
	}
	if len(token) == 0 {
		return "", errors.New("the trigger has no write token")
	}
	n := ref[1:]
	done := "assigned " + s.Repo + ref + " to " + s.Assignee
	if s.Source == SourceGitHubIssues {
		u := r.base(SourceGitHubIssues, "") + "/repos/" + s.Repo + "/issues/" + n + "/assignees"
		hdr := map[string]string{"Authorization": "Bearer " + string(token), "Accept": "application/vnd.github+json"}
		if err := r.do(ctx, "assign", http.MethodPost, u, hdr, map[string][]string{"assignees": {s.Assignee}}, nil); err != nil {
			return "", err
		}
		return done, nil
	}
	// Forgejo's issue edit replaces the assignees: keep the ones there.
	u := r.base(SourceForgejoIssues, s.Site) + "/api/v1/repos/" + s.Repo + "/issues/" + n
	hdr := map[string]string{"Authorization": "token " + string(token)}
	var cur struct {
		Assignees []struct {
			Login string `json:"login"`
		} `json:"assignees"`
	}
	if err := r.doCap(ctx, "issue", http.MethodGet, u, hdr, nil, &cur, listAnswerCap); err != nil {
		return "", err
	}
	var who []string
	for _, a := range cur.Assignees {
		if strings.EqualFold(a.Login, s.Assignee) {
			return done + " (already)", nil
		}
		who = append(who, a.Login)
	}
	if err := r.do(ctx, "assign", http.MethodPatch, u, hdr, map[string][]string{"assignees": append(who, s.Assignee)}, nil); err != nil {
		return "", err
	}
	return done, nil
}
