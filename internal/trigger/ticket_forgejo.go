// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// HOSTS-2: Forgejo Issues. Forgejo (and Gitea, whose API it keeps) is
// self-hosted, so the trigger names its host with --site; codeberg.org is one.
const SourceForgejoIssues = "forgejo-issues"

// Forgejo signs the raw body with HMAC-SHA256 as bare hex. Forgejo sends both
// the X-Forgejo-* and the X-Gitea-* names; Gitea sends only the latter.
const (
	ForgejoEventHeader     = "X-Forgejo-Event"
	ForgejoSignatureHeader = "X-Forgejo-Signature"
	ForgejoDeliveryHeader  = "X-Forgejo-Delivery"
	GiteaEventHeader       = "X-Gitea-Event"
	GiteaSignatureHeader   = "X-Gitea-Signature"
	GiteaDeliveryHeader    = "X-Gitea-Delivery"
)

// forgejoLoginPattern is a Forgejo user name.
var forgejoLoginPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,39}$`)

// forgejoHeader reads the X-Forgejo-* header, else its X-Gitea-* twin.
func forgejoHeader(r *http.Request, forgejo, gitea string) string {
	if v := r.Header.Get(forgejo); v != "" {
		return v
	}
	return r.Header.Get(gitea)
}

type fjEvent struct {
	Action string `json:"action"`
	Issue  *struct {
		Number    int       `json:"number"`
		Title     string    `json:"title"`
		URL       string    `json:"html_url"`
		Labels    []ghLabel `json:"labels"`
		Assignees []ghUser  `json:"assignees"`
	} `json:"issue"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// MatchForgejo decides whether a verified Forgejo delivery fires: an issues
// event whose action is on the spec, with the label (or the --assignee) on the
// issue. Forgejo drops labels and assignees set by someone without write
// access to the repository's issues, so their presence is the gate. The
// issue URL must be on the trigger's --site.
func MatchForgejo(s Spec, event string, body []byte) (*Ticket, string) {
	if event != "issues" {
		return nil, fmt.Sprintf("event %q is not issues", orNone(event))
	}
	var ev fjEvent
	if err := json.Unmarshal(body, &ev); err != nil || ev.Issue == nil {
		return nil, "not a Forgejo issues payload"
	}
	if !slices.Contains(s.Actions(), ev.Action) {
		return nil, fmt.Sprintf("action %q is not one of %s", ev.Action, strings.Join(s.Actions(), ","))
	}
	if s.Repo != "" && !strings.EqualFold(s.Repo, ev.Repository.FullName) {
		return nil, "other repository"
	}
	if s.Assignee != "" {
		if !slices.ContainsFunc(ev.Issue.Assignees, func(u ghUser) bool { return strings.EqualFold(u.Login, s.Assignee) }) {
			return nil, "the issue is not assigned to the user"
		}
	} else if !slices.ContainsFunc(ev.Issue.Labels, func(l ghLabel) bool { return strings.EqualFold(l.Name, s.Label) }) {
		return nil, "the issue does not carry the label"
	}
	if !repoPattern.MatchString(ev.Repository.FullName) || !noDotSegments(ev.Repository.FullName) || ev.Issue.Number <= 0 {
		return nil, "malformed repository or issue number"
	}
	want := "https://" + strings.ToLower(s.Site) + "/" + ev.Repository.FullName + "/issues/" + strconv.Itoa(ev.Issue.Number)
	if !strings.EqualFold(ev.Issue.URL, want) {
		return nil, "issue URL is not the repository's issue on the trigger's --site"
	}
	t := &Ticket{Source: SourceForgejoIssues, Where: ev.Repository.FullName, Ref: "#" + strconv.Itoa(ev.Issue.Number),
		URL: ev.Issue.URL, Title: ev.Issue.Title}
	for _, l := range ev.Issue.Labels {
		t.Labels = append(t.Labels, l.Name)
	}
	return t, ""
}

func (r *Reporter) forgejo(ctx context.Context, s Spec, ref TicketRef, token []byte, body string) (string, error) {
	if !repoPattern.MatchString(ref.Where) || !noDotSegments(ref.Where) || !issueNumPattern.MatchString(ref.Ref) || !hostPattern.MatchString(s.Site) {
		return "", errors.New("stored Forgejo ticket is malformed")
	}
	if t, err := url.Parse(ref.URL); err != nil || !strings.EqualFold(t.Host, s.Site) {
		return "", fmt.Errorf("the ticket is not on %s", s.Site)
	}
	u := r.base(SourceForgejoIssues, s.Site) + "/api/v1/repos/" + ref.Where + "/issues/" + ref.Ref[1:] + "/comments"
	if err := r.do(ctx, "comment", http.MethodPost, u, map[string]string{"Authorization": "token " + string(token)}, map[string]string{"body": body}, nil); err != nil {
		return "", err
	}
	return commentPosted, nil
}
