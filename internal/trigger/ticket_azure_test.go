// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// HOSTS-2: Azure DevOps Boards work items as a ticket source.

func TestSpecValidateAzure(t *testing.T) {
	cases := []struct {
		name string
		s    Spec
		ok   bool
	}{
		{"azure", Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web"}, true},
		{"azure server", Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "DefaultCollection/web", Site: "tfs.acme.com"}, true},
		{"azure created only", Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web", On: []string{"created"}}, true},
		{"azure reply", Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web", ReplyToken: "ADO_PAT", Ack: true}, true},
		{"azure no repo", Spec{Source: SourceAzureDevOps, Label: "agent"}, false},
		{"azure bad repo", Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web/x"}, false},
		{"azure dot repo", Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/.."}, false},
		{"azure no label", Spec{Source: SourceAzureDevOps, Repo: "fabrikam/web"}, false},
		{"azure bad site", Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web", Site: "https://dev.azure.com"}, false},
		{"azure bad action", Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web", On: []string{"deleted"}}, false},
		{"azure assignee", Spec{Source: SourceAzureDevOps, Assignee: "bot", Repo: "fabrikam/web"}, false},
		{"azure auth", Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web", Auth: AuthSigned}, false},
		{"azure done state", Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web", ReplyToken: "T", DoneState: "Done"}, false},
	}
	for _, c := range cases {
		if err := c.s.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: Validate = %v, want ok=%v", c.name, err, c.ok)
		}
	}
	if !strings.Contains(strings.Join(Sources(), " "), SourceAzureDevOps) {
		t.Error("Sources() does not list azure-devops")
	}
	if got := strings.Join((Spec{Source: SourceAzureDevOps}).Actions(), ","); got != "created,updated" {
		t.Errorf("default actions = %q", got)
	}
}

const adoAPI = "https://dev.azure.com/fabrikam/_apis/wit/workItems/5"

// adoPayload is a service hook delivery. created carries the item's fields;
// updated carries the changed fields as oldValue/newValue and the whole item
// under revision.
func adoPayload(event, apiURL, project, tags, oldTags string) []byte {
	full := map[string]any{"System.TeamProject": project, "System.Title": "Broken link on pricing", "System.Tags": tags}
	res := map[string]any{"id": 5, "rev": 2, "fields": full, "url": apiURL}
	if event == "workitem.updated" {
		res = map[string]any{
			"id":         11,
			"workItemId": 5,
			"rev":        2,
			"fields":     map[string]any{"System.Tags": map[string]string{"oldValue": oldTags, "newValue": tags}},
			"revision":   map[string]any{"id": 5, "rev": 2, "fields": full, "url": apiURL},
			"url":        apiURL + "/updates/11",
		}
	}
	b, _ := json.Marshal(map[string]any{"id": "n-1", "eventType": event, "publisherId": "tfs", "resource": res})
	return b
}

func TestMatchAzureFires(t *testing.T) {
	s := Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web"}
	tk, why := MatchAzureDevOps(s, adoPayload("workitem.created", adoAPI, "Web", "bug; Agent", ""))
	if tk == nil {
		t.Fatalf("created: not fired: %s", why)
	}
	if tk.Source != SourceAzureDevOps || tk.Where != "fabrikam/web" || tk.Ref != "#5" ||
		tk.URL != "https://dev.azure.com/fabrikam/web/_workitems/edit/5" || tk.Title != "Broken link on pricing" ||
		strings.Join(tk.Labels, ",") != "bug,Agent" {
		t.Fatalf("ticket = %+v", tk)
	}
	if tk, why := MatchAzureDevOps(s, adoPayload("workitem.updated", adoAPI, "Web", "bug; agent", "bug")); tk == nil {
		t.Fatalf("tag added: not fired: %s", why)
	} else if tk.Ref != "#5" {
		t.Fatalf("updated ref = %q", tk.Ref)
	}
	srv := Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "DefaultCollection/web", Site: "tfs.acme.com"}
	if tk, why := MatchAzureDevOps(srv, adoPayload("workitem.created", "https://tfs.acme.com/DefaultCollection/_apis/wit/workItems/5", "web", "agent", "")); tk == nil {
		t.Fatalf("server: not fired: %s", why)
	}
}

func TestMatchAzureIgnores(t *testing.T) {
	s := Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web"}
	created := Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web", On: []string{"created"}}
	cases := []struct {
		name string
		spec Spec
		body []byte
	}{
		{"other event", s, adoPayload("workitem.deleted", adoAPI, "web", "agent", "")},
		{"created without tag", s, adoPayload("workitem.created", adoAPI, "web", "bug; agentic", "")},
		{"updated, tag already there", s, adoPayload("workitem.updated", adoAPI, "web", "agent; bug", "agent")},
		{"updated, no tag change", s, adoPayload("workitem.updated", adoAPI, "web", "", "")},
		{"updated, not on spec", created, adoPayload("workitem.updated", adoAPI, "web", "agent", "")},
		{"other project", s, adoPayload("workitem.created", adoAPI, "mobile", "agent", "")},
		{"other organization", s, adoPayload("workitem.created", "https://dev.azure.com/contoso/_apis/wit/workItems/5", "web", "agent", "")},
		{"other host", s, adoPayload("workitem.created", "https://evil.example/fabrikam/_apis/wit/workItems/5", "web", "agent", "")},
		{"http api", s, adoPayload("workitem.created", "http://dev.azure.com/fabrikam/_apis/wit/workItems/5", "web", "agent", "")},
		{"url not the item", s, adoPayload("workitem.created", "https://dev.azure.com/fabrikam/_apis/wit/workItems/6", "web", "agent", "")},
		{"not json", s, []byte("nope")},
	}
	for _, c := range cases {
		tk, why := MatchAzureDevOps(c.spec, c.body)
		if tk != nil {
			t.Errorf("%s: fired %+v", c.name, tk)
		}
		if why == "" {
			t.Errorf("%s: ignored without a reason", c.name)
		}
	}
}

func TestVerifyBasicPassword(t *testing.T) {
	secret := []byte("synthetic-ado-secret")
	basic := func(user, pass string) string {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	}
	if !VerifyBasicPassword(secret, basic("rysh", "synthetic-ado-secret")) || !VerifyBasicPassword(secret, basic("", "synthetic-ado-secret")) {
		t.Fatal("good password refused")
	}
	for name, h := range map[string]string{
		"wrong":     basic("rysh", "synthetic-ado-secreT"),
		"as user":   basic("synthetic-ado-secret", ""),
		"bearer":    "Bearer synthetic-ado-secret",
		"not b64":   "Basic !!!",
		"no colon":  "Basic " + base64.StdEncoding.EncodeToString(secret),
		"empty":     "",
		"raw value": "synthetic-ado-secret",
	} {
		if VerifyBasicPassword(secret, h) {
			t.Errorf("%s: accepted", name)
		}
	}
	if VerifyBasicPassword(nil, basic("", "")) {
		t.Error("empty secret verified")
	}
}

func TestTicketLineAzure(t *testing.T) {
	a := &Ticket{Source: SourceAzureDevOps, Where: "fabrikam/web", Ref: "#5", URL: "https://dev.azure.com/fabrikam/web/_workitems/edit/5", Title: "t"}
	if l := a.Line(); !strings.Contains(l, "ticket from Azure DevOps") || !strings.Contains(l, "fabrikam/web#5") || a.Summary() != "azure fabrikam/web#5" {
		t.Fatalf("azure line %q summary %q", l, a.Summary())
	}
}

func newAzureFixture(t *testing.T) *handlerFixture {
	t.Helper()
	f := newFixture(t)
	f.now = linNow
	f.h.Secret = func(name string) ([]byte, bool) {
		if name == "ado" {
			return f.secret, true
		}
		return nil, false
	}
	f.h.Spec = func(name string) (Spec, bool) {
		if name == "ado" {
			return Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web"}, true
		}
		return Spec{}, false
	}
	return f
}

func TestAzureHTTPBasicAuth(t *testing.T) {
	f := newAzureFixture(t)
	body := adoPayload("workitem.created", adoAPI, "web", "agent", "")
	basic := "Basic " + base64.StdEncoding.EncodeToString(append([]byte("rysh:"), f.secret...))
	for name, hdr := range map[string]map[string]string{
		"wrong password": {"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("rysh:nope"))},
		"rysh header":    {SignatureHeader: Sign(f.secret, body)},
		"gitlab token":   {GitLabTokenHeader: string(f.secret)},
		"no auth":        {},
	} {
		if rec := f.post(t, "/t/ado", body, hdr); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", name, rec.Code)
		}
	}
	rec := f.post(t, "/t/ado", body, map[string]string{"Authorization": basic})
	if rec.Code != http.StatusAccepted || f.firer.count() != 1 || f.firer.calls[0].Ticket == nil {
		t.Fatalf("basic: %d %s", rec.Code, rec.Body)
	}
}

var adoToken = []byte("synthetic-ado-pat")

func TestReplyAzureComment(t *testing.T) {
	f := newFakeTracker(t, nil)
	s := Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web", ReplyToken: "ADO_PAT"}
	ref := TicketRef{Source: SourceAzureDevOps, Where: "fabrikam/web", Ref: "#5", URL: "https://dev.azure.com/fabrikam/web/_workitems/edit/5"}
	sum, err := f.reporter().Send(context.Background(), s, ref, adoToken, Reply{PR: prURL})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	reqs := f.requests()
	if len(reqs) != 1 || reqs[0].Method != "POST" || reqs[0].Path != "/fabrikam/web/_apis/wit/workItems/5/comments" {
		t.Fatalf("requests = %+v", reqs)
	}
	if reqs[0].Auth != "Basic "+base64.StdEncoding.EncodeToString(append([]byte(":"), adoToken...)) || reqs[0].Token != "" {
		t.Error("Azure DevOps request does not carry the PAT as Basic :<pat>")
	}
	if text, _ := reqs[0].Body["text"].(string); !strings.Contains(text, prURL) || !strings.Contains(sum, "comment posted") {
		t.Errorf("body %v summary %q", reqs[0].Body, sum)
	}
	if got := defaultReplyBase(SourceAzureDevOps, ""); got != "https://dev.azure.com" {
		t.Errorf("reply base = %q", got)
	}
	if got := defaultReplyBase(SourceAzureDevOps, "tfs.acme.com"); got != "https://tfs.acme.com" {
		t.Errorf("server reply base = %q", got)
	}
}

func TestReplyAzureRefusesTicketElsewhere(t *testing.T) {
	f := newFakeTracker(t, nil)
	s := Spec{Source: SourceAzureDevOps, Label: "agent", Repo: "fabrikam/web", ReplyToken: "ADO_PAT"}
	for name, ref := range map[string]TicketRef{
		"other host":    {Source: SourceAzureDevOps, Where: "fabrikam/web", Ref: "#5", URL: "https://tfs.acme.com/fabrikam/web/_workitems/edit/5"},
		"other project": {Source: SourceAzureDevOps, Where: "fabrikam/mobile", Ref: "#5", URL: "https://dev.azure.com/fabrikam/mobile/_workitems/edit/5"},
		"bad ref":       {Source: SourceAzureDevOps, Where: "fabrikam/web", Ref: "#0", URL: "https://dev.azure.com/fabrikam/web/_workitems/edit/0"},
	} {
		if _, err := f.reporter().Send(context.Background(), s, ref, adoToken, Reply{}); err == nil {
			t.Errorf("%s: replied", name)
		}
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests sent", n)
	}
}
