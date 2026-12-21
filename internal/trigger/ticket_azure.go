// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// HOSTS-2: Azure DevOps Boards. A trigger names its organization and project
// with --repo <org>/<project>; --site is the host (dev.azure.com, or an Azure
// DevOps Server host whose collection takes the organization's place).
const SourceAzureDevOps = "azure-devops"

// azureDefaultSite is the Azure DevOps Services host.
const azureDefaultSite = "dev.azure.com"

func azureSite(site string) string {
	if site == "" {
		return azureDefaultSite
	}
	return site
}

// adoFields holds the work item fields rysh reads.
type adoFields struct {
	Project string `json:"System.TeamProject"`
	Title   string `json:"System.Title"`
	Tags    string `json:"System.Tags"`
}

type adoEvent struct {
	EventType string `json:"eventType"`
	Resource  struct {
		ID         int    `json:"id"`
		WorkItemID int    `json:"workItemId"`
		URL        string `json:"url"`
		// Fields is the item's fields on created, the changed fields as
		// {oldValue, newValue} on updated.
		Fields   json.RawMessage `json:"fields"`
		Revision *struct {
			ID     int       `json:"id"`
			URL    string    `json:"url"`
			Fields adoFields `json:"fields"`
		} `json:"revision"`
	} `json:"resource"`
}

// adoTagChange is System.Tags in a workitem.updated resource's fields.
type adoTagChange struct {
	Tags *struct {
		Old string `json:"oldValue"`
		New string `json:"newValue"`
	} `json:"System.Tags"`
}

// adoTags splits Azure DevOps' "a; b" tag list.
func adoTags(s string) []string {
	var out []string
	for _, t := range strings.Split(s, ";") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// azureItemURL checks a work item's REST URL: https on the site, the
// organization (or collection) as the first segment, an optional project
// segment, then _apis/wit/workItems/<id>.
func azureItemURL(raw, site, org string, id int) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || !strings.EqualFold(u.Host, site) {
		return false
	}
	seg := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if len(seg) != 5 && len(seg) != 6 {
		return false
	}
	tail := seg[len(seg)-4:]
	return strings.EqualFold(seg[0], org) && tail[0] == "_apis" && tail[1] == "wit" &&
		strings.EqualFold(tail[2], "workItems") && tail[3] == strconv.Itoa(id)
}

// MatchAzureDevOps decides whether a verified Azure DevOps service hook
// delivery fires: workitem.created with the tag on the item, or
// workitem.updated that just added it, in the trigger's project. Tags take
// a Contributor's rights in the project.
func MatchAzureDevOps(s Spec, body []byte) (*Ticket, string) {
	var ev adoEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return nil, "not an Azure DevOps payload"
	}
	action, ok := strings.CutPrefix(ev.EventType, "workitem.")
	if !ok || (action != "created" && action != "updated") {
		return nil, fmt.Sprintf("event %q is not workitem.created or workitem.updated", orNone(ev.EventType))
	}
	if !slices.Contains(s.Actions(), action) {
		return nil, fmt.Sprintf("action %q is not one of %s", action, strings.Join(s.Actions(), ","))
	}
	var (
		id, apiURL = ev.Resource.ID, ev.Resource.URL
		fields     adoFields
		change     adoTagChange
	)
	if action == "updated" {
		if ev.Resource.Revision == nil || ev.Resource.Revision.ID != ev.Resource.WorkItemID ||
			json.Unmarshal(ev.Resource.Fields, &change) != nil {
			return nil, "not a work item update"
		}
		id, apiURL, fields = ev.Resource.WorkItemID, ev.Resource.Revision.URL, ev.Resource.Revision.Fields
	} else if json.Unmarshal(ev.Resource.Fields, &fields) != nil {
		return nil, "not a work item"
	}
	org, project, _ := strings.Cut(s.Repo, "/")
	if !strings.EqualFold(fields.Project, project) {
		return nil, "other project"
	}
	has := func(tags string) bool {
		return slices.ContainsFunc(adoTags(tags), func(t string) bool { return strings.EqualFold(t, s.Label) })
	}
	if action == "updated" {
		if change.Tags == nil || !has(change.Tags.New) || has(change.Tags.Old) {
			return nil, "the tag was not just added"
		}
	} else if !has(fields.Tags) {
		return nil, "the work item does not carry the tag"
	}
	if id <= 0 {
		return nil, "malformed work item id"
	}
	site := strings.ToLower(azureSite(s.Site))
	if !azureItemURL(apiURL, site, org, id) {
		return nil, "work item URL is not the organization's on the trigger's --site"
	}
	n := strconv.Itoa(id)
	return &Ticket{Source: SourceAzureDevOps, Where: s.Repo, Ref: "#" + n,
		URL:   "https://" + site + "/" + org + "/" + url.PathEscape(project) + "/_workitems/edit/" + n,
		Title: fields.Title, Labels: adoTags(fields.Tags)}, ""
}

// VerifyBasicPassword checks the password of a Basic Authorization header
// against the secret in constant time; the user name is not checked. Azure
// DevOps web hooks have no signature: like a GitLab token it is a value sent
// as-is, so the tunnel must be TLS end to end.
func VerifyBasicPassword(secret []byte, header string) bool {
	enc, ok := strings.CutPrefix(header, "Basic ")
	if !ok || len(secret) == 0 {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return false
	}
	_, pass, ok := strings.Cut(string(raw), ":")
	return ok && subtle.ConstantTimeCompare(secret, []byte(pass)) == 1
}

// azureBasic is the Authorization value for a PAT: Basic with an empty user.
func azureBasic(token []byte) string {
	return "Basic " + base64.StdEncoding.EncodeToString(append([]byte(":"), token...))
}

// azureCommentHTML is the reply as Azure DevOps comment HTML: escaped, one
// line per <br>.
func azureCommentHTML(body string) string {
	return strings.ReplaceAll(html.EscapeString(body), "\n", "<br>")
}

func (r *Reporter) azure(ctx context.Context, s Spec, ref TicketRef, token []byte, body string) (string, error) {
	if !strings.EqualFold(ref.Where, s.Repo) || !repoPattern.MatchString(s.Repo) || !noDotSegments(s.Repo) || !issueNumPattern.MatchString(ref.Ref) {
		return "", errors.New("stored Azure DevOps work item is malformed or not in the trigger's project")
	}
	site := azureSite(s.Site)
	if t, err := url.Parse(ref.URL); err != nil || !strings.EqualFold(t.Host, site) {
		return "", fmt.Errorf("the work item is not on %s", site)
	}
	org, project, _ := strings.Cut(s.Repo, "/")
	u := r.base(SourceAzureDevOps, s.Site) + "/" + org + "/" + url.PathEscape(project) + "/_apis/wit/workItems/" + ref.Ref[1:] + "/comments?api-version=7.1-preview.4"
	hdr := map[string]string{"Authorization": azureBasic(token)}
	if err := r.do(ctx, "comment", http.MethodPost, u, hdr, map[string]string{"text": azureCommentHTML(body)}, nil); err != nil {
		return "", err
	}
	return commentPosted, nil
}
