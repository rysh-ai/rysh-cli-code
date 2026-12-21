// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Ticket sources, part 2 (G2b).
const (
	SourceJira         = "jira"
	SourceGitLabIssues = "gitlab-issues"
)

// GitLab authentication modes. "token" compares X-Gitlab-Token with the secret
// (every GitLab version has it; it is a bearer value, not a signature).
// "signed" requires a Standard Webhooks signature over id, timestamp and body
// and refuses the token header, for GitLab instances that sign.
const (
	AuthToken  = "token"
	AuthSigned = "signed"
)

// Headers. Jira signs with "sha256=<hex HMAC>" in X-Hub-Signature, the scheme
// Verify checks.
const (
	JiraSignatureHeader    = "X-Hub-Signature"
	JiraDeliveryHeader     = "X-Atlassian-Webhook-Identifier"
	GitLabTokenHeader      = "X-Gitlab-Token"
	GitLabEventHeader      = "X-Gitlab-Event"
	GitLabDeliveryHeader   = "X-Gitlab-Event-UUID"
	WebhookIDHeader        = "Webhook-Id"
	WebhookTimestampHeader = "Webhook-Timestamp"
	WebhookSignatureHeader = "Webhook-Signature"
)

// StandardWebhookMaxSkew is the Standard Webhooks timestamp tolerance.
const StandardWebhookMaxSkew = 5 * time.Minute

var (
	hostPattern        = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	jiraProjectPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,19}$`)
	jiraKeyPattern     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,19}-[0-9]{1,9}$`)
	gitlabPathPattern  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}(/[A-Za-z0-9_.-]{1,100})+$`)
)

// ---------------------------------------------------------------------------
// Jira
// ---------------------------------------------------------------------------

type jiraEvent struct {
	WebhookEvent string `json:"webhookEvent"`
	Issue        *struct {
		Key    string `json:"key"`
		Self   string `json:"self"`
		Fields struct {
			Summary string   `json:"summary"`
			Labels  []string `json:"labels"`
			Project struct {
				Key string `json:"key"`
			} `json:"project"`
			Assignee *struct {
				AccountID string `json:"accountId"`
			} `json:"assignee"`
		} `json:"fields"`
	} `json:"issue"`
	Changelog struct {
		Items []struct {
			Field      string `json:"field"`
			FieldID    string `json:"fieldId"`
			From       string `json:"from"`
			FromString string `json:"fromString"`
			ToString   string `json:"toString"`
		} `json:"items"`
	} `json:"changelog"`
}

var jiraActions = map[string]string{"jira:issue_created": "created", "jira:issue_updated": "updated"}

// MatchJira decides whether a verified Jira delivery fires: an issue created
// with the label, or updated so that the label was just added. The issue's
// own REST URL must be on the configured site; the ticket URL is built from
// the site and the key, never taken from the payload. With --assignee: created
// assigned to the account, or updated with an assignee change that left the
// issue assigned to it (the issue's own assignee decides, not the change's
// "to", whose form Jira does not document for user fields).
func MatchJira(s Spec, body []byte) (*Ticket, string) {
	var ev jiraEvent
	if err := json.Unmarshal(body, &ev); err != nil || ev.Issue == nil {
		return nil, "not a Jira issue payload"
	}
	action, ok := jiraActions[ev.WebhookEvent]
	if !ok {
		return nil, fmt.Sprintf("event %q is not an issue create or update", orNone(ev.WebhookEvent))
	}
	if !slices.Contains(s.Actions(), action) {
		return nil, fmt.Sprintf("action %q is not one of %s", action, strings.Join(s.Actions(), ","))
	}
	u, err := url.Parse(ev.Issue.Self)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, s.Site) {
		return nil, "the issue is not on the configured site"
	}
	if s.Project != "" && ev.Issue.Fields.Project.Key != s.Project {
		return nil, "other project"
	}
	if !jiraKeyPattern.MatchString(ev.Issue.Key) || !jiraProjectPattern.MatchString(ev.Issue.Fields.Project.Key) {
		return nil, "malformed issue key or project"
	}
	has := func(list []string) bool {
		return slices.ContainsFunc(list, func(l string) bool { return strings.EqualFold(l, s.Label) })
	}
	switch {
	case s.Assignee != "":
		if a := ev.Issue.Fields.Assignee; a == nil || a.AccountID != s.Assignee {
			return nil, "the issue is not assigned to the user"
		}
		if action == "updated" {
			assigned := false
			for _, it := range ev.Changelog.Items {
				if (it.FieldID == "assignee" || it.Field == "assignee") && it.From != s.Assignee {
					assigned = true
				}
			}
			if !assigned {
				return nil, "the user was not just assigned"
			}
		}
	case action == "created":
		if !has(ev.Issue.Fields.Labels) {
			return nil, "the issue does not carry the label"
		}
	case action == "updated":
		added := false
		for _, it := range ev.Changelog.Items {
			// Jira labels hold no spaces; the change strings are space-separated lists.
			if it.Field == "labels" && has(strings.Fields(it.ToString)) && !has(strings.Fields(it.FromString)) {
				added = true
			}
		}
		if !added {
			return nil, "the label was not just added"
		}
	}
	return &Ticket{Source: SourceJira, Where: ev.Issue.Fields.Project.Key, Ref: ev.Issue.Key,
		URL: "https://" + strings.ToLower(s.Site) + "/browse/" + ev.Issue.Key, Title: ev.Issue.Fields.Summary,
		Labels: ev.Issue.Fields.Labels}, ""
}

// ---------------------------------------------------------------------------
// GitLab Issues
// ---------------------------------------------------------------------------

type glLabel struct {
	Title string `json:"title"`
}

type glEvent struct {
	ObjectKind string `json:"object_kind"`
	Project    struct {
		Path   string `json:"path_with_namespace"`
		WebURL string `json:"web_url"`
	} `json:"project"`
	Attrs *struct {
		IID    int    `json:"iid"`
		Title  string `json:"title"`
		Action string `json:"action"`
		URL    string `json:"url"`
	} `json:"object_attributes"`
	Labels  []glLabel `json:"labels"`
	Changes struct {
		Labels *struct {
			Previous []glLabel `json:"previous"`
			Current  []glLabel `json:"current"`
		} `json:"labels"`
	} `json:"changes"`
}

// MatchGitLab decides whether a verified GitLab delivery fires: an "Issue
// Hook" (confidential issues are not passed on) whose action is on the spec;
// open/reopen need the label on the issue, update needs it just added. Only
// project members with rights can set labels, also through quick actions.
func MatchGitLab(s Spec, event string, body []byte) (*Ticket, string) {
	if event != "Issue Hook" {
		return nil, fmt.Sprintf("event %q is not Issue Hook", orNone(event))
	}
	var ev glEvent
	if err := json.Unmarshal(body, &ev); err != nil || ev.ObjectKind != "issue" || ev.Attrs == nil {
		return nil, "not a GitLab issue payload"
	}
	if !slices.Contains(s.Actions(), ev.Attrs.Action) {
		return nil, fmt.Sprintf("action %q is not one of %s", ev.Attrs.Action, strings.Join(s.Actions(), ","))
	}
	if s.Repo != "" && !strings.EqualFold(s.Repo, ev.Project.Path) {
		return nil, "other project"
	}
	has := func(list []glLabel) bool {
		return slices.ContainsFunc(list, func(l glLabel) bool { return strings.EqualFold(l.Title, s.Label) })
	}
	if ev.Attrs.Action == "update" {
		if ev.Changes.Labels == nil || !has(ev.Changes.Labels.Current) || has(ev.Changes.Labels.Previous) {
			return nil, "the label was not just added"
		}
	} else if !has(ev.Labels) {
		return nil, "the issue does not carry the label"
	}
	if !validGitLabPath(ev.Project.Path) || ev.Attrs.IID <= 0 {
		return nil, "malformed project path or issue number"
	}
	web, err := url.Parse(ev.Project.WebURL)
	if err != nil || web.Scheme != "https" || web.Host == "" || !strings.EqualFold(strings.Trim(web.Path, "/"), ev.Project.Path) {
		return nil, "project URL is not https or not the project's path"
	}
	if s.Site != "" && !strings.EqualFold(web.Host, s.Site) {
		return nil, "project is not on the trigger's --site"
	}
	want := strings.TrimRight(ev.Project.WebURL, "/") + "/-/issues/" + strconv.Itoa(ev.Attrs.IID)
	if ev.Attrs.URL != want {
		return nil, "issue URL is not the project's issue"
	}
	t := &Ticket{Source: SourceGitLabIssues, Where: ev.Project.Path, Ref: "#" + strconv.Itoa(ev.Attrs.IID),
		URL: want, Title: ev.Attrs.Title}
	for _, l := range ev.Labels {
		t.Labels = append(t.Labels, l.Title)
	}
	return t, ""
}

// VerifyToken compares a bearer token header with the secret in constant time.
func VerifyToken(secret []byte, header string) bool {
	return len(secret) > 0 && subtle.ConstantTimeCompare(secret, []byte(header)) == 1
}

// VerifyStandardWebhook checks a Standard Webhooks signature: one of the
// space-separated "v1,<base64>" entries must be the HMAC-SHA256 of
// "<id>.<timestamp>.<body>", and the timestamp (seconds) must be within
// StandardWebhookMaxSkew of now. A "whsec_" secret is base64-decoded to the
// key; any other secret is used as is.
func VerifyStandardWebhook(secret []byte, id, ts, sig string, body []byte, now time.Time) bool {
	key := secret
	if rest, ok := strings.CutPrefix(string(secret), "whsec_"); ok {
		k, err := base64.StdEncoding.DecodeString(rest)
		if err != nil {
			return false
		}
		key = k
	}
	if len(key) == 0 || id == "" {
		return false
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	if d := now.Sub(time.Unix(sec, 0)); d > StandardWebhookMaxSkew || d < -StandardWebhookMaxSkew {
		return false
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(id + "." + ts + "."))
	m.Write(body)
	want := m.Sum(nil)
	ok := false
	for _, part := range strings.Fields(sig) {
		v, found := strings.CutPrefix(part, "v1,")
		if !found {
			continue
		}
		got, err := base64.StdEncoding.DecodeString(v)
		if err == nil && hmac.Equal(got, want) {
			ok = true
		}
	}
	return ok
}

// validGitLabPath reports whether p is a group/.../project path of at most
// 255 characters.
func validGitLabPath(p string) bool { return len(p) <= 255 && gitlabPathPattern.MatchString(p) }
