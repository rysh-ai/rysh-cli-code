// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// HOSTS-2: Forgejo (Gitea-compatible) issues as a ticket source.

func TestSpecValidateForgejo(t *testing.T) {
	cases := []struct {
		name string
		s    Spec
		ok   bool
	}{
		{"forgejo", Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org"}, true},
		{"forgejo repo", Spec{Source: SourceForgejoIssues, Label: "agent", Site: "git.acme.com", Repo: "acme/web"}, true},
		{"forgejo assignee", Spec{Source: SourceForgejoIssues, Assignee: "rysh.bot", Site: "codeberg.org"}, true},
		{"forgejo reply", Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org", ReplyToken: "FJ_TOKEN", Ack: true}, true},
		{"forgejo no site", Spec{Source: SourceForgejoIssues, Label: "agent"}, false},
		{"forgejo bad site", Spec{Source: SourceForgejoIssues, Label: "agent", Site: "https://codeberg.org"}, false},
		{"forgejo no label", Spec{Source: SourceForgejoIssues, Site: "codeberg.org"}, false},
		{"forgejo bad repo", Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org", Repo: "a/b/c"}, false},
		{"forgejo bad action", Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org", On: []string{"closed"}}, false},
		{"forgejo auth", Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org", Auth: AuthSigned}, false},
		{"forgejo done state", Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org", ReplyToken: "T", DoneState: "closed"}, false},
		{"forgejo bad assignee", Spec{Source: SourceForgejoIssues, Assignee: "a b", Site: "codeberg.org"}, false},
	}
	for _, c := range cases {
		if err := c.s.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: Validate = %v, want ok=%v", c.name, err, c.ok)
		}
	}
	if !strings.Contains(strings.Join(Sources(), " "), SourceForgejoIssues) {
		t.Error("Sources() does not list forgejo-issues")
	}
	if got := strings.Join((Spec{Source: SourceForgejoIssues}).Actions(), ","); got != "opened,label_updated" {
		t.Errorf("default actions = %q", got)
	}
	if got := strings.Join((Spec{Source: SourceForgejoIssues, Assignee: "bot"}).Actions(), ","); got != "assigned" {
		t.Errorf("assignee default actions = %q", got)
	}
}

const fjWeb = "https://codeberg.org/acme/web"

// fjPayload is a Forgejo/Gitea issues delivery.
func fjPayload(action, repoWeb string, labels, assignees []string) []byte {
	var ls, as []map[string]string
	for _, l := range labels {
		ls = append(ls, map[string]string{"name": l})
	}
	for _, a := range assignees {
		as = append(as, map[string]string{"login": a})
	}
	full := strings.Join(strings.Split(repoWeb, "/")[3:], "/")
	p := map[string]any{
		"action": action,
		"number": 7,
		"issue": map[string]any{
			"number":    7,
			"title":     "Broken link on pricing",
			"html_url":  repoWeb + "/issues/7",
			"user":      map[string]string{"login": "someone"},
			"labels":    ls,
			"assignees": as,
		},
		"repository": map[string]any{"full_name": full, "html_url": repoWeb},
		"sender":     map[string]string{"login": "maintainer"},
	}
	b, _ := json.Marshal(p)
	return b
}

func TestMatchForgejoFires(t *testing.T) {
	s := Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org"}
	tk, why := MatchForgejo(s, "issues", fjPayload("label_updated", fjWeb, []string{"bug", "Agent"}, nil))
	if tk == nil {
		t.Fatalf("label_updated: not fired: %s", why)
	}
	if tk.Source != SourceForgejoIssues || tk.Where != "acme/web" || tk.Ref != "#7" ||
		tk.URL != fjWeb+"/issues/7" || tk.Title != "Broken link on pricing" || len(tk.Labels) != 2 {
		t.Fatalf("ticket = %+v", tk)
	}
	if tk, why := MatchForgejo(s, "issues", fjPayload("opened", fjWeb, []string{"agent"}, nil)); tk == nil {
		t.Fatalf("opened: not fired: %s", why)
	}
	self := Spec{Source: SourceForgejoIssues, Label: "agent", Site: "git.acme.com", Repo: "acme/web"}
	if tk, why := MatchForgejo(self, "issues", fjPayload("opened", "https://git.acme.com/acme/web", []string{"agent"}, nil)); tk == nil {
		t.Fatalf("self-hosted: not fired: %s", why)
	}
	as := Spec{Source: SourceForgejoIssues, Assignee: "rysh-bot", Site: "codeberg.org"}
	if tk, why := MatchForgejo(as, "issues", fjPayload("assigned", fjWeb, nil, []string{"Rysh-Bot"})); tk == nil {
		t.Fatalf("assigned: not fired: %s", why)
	}
}

func TestMatchForgejoIgnores(t *testing.T) {
	s := Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org"}
	repo := Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org", Repo: "acme/other"}
	as := Spec{Source: SourceForgejoIssues, Assignee: "rysh-bot", Site: "codeberg.org"}
	badURL := func() []byte {
		var p map[string]any
		_ = json.Unmarshal(fjPayload("opened", fjWeb, []string{"agent"}, nil), &p)
		p["issue"].(map[string]any)["html_url"] = "https://evil.example/acme/web/issues/7"
		b, _ := json.Marshal(p)
		return b
	}()
	cases := []struct {
		name  string
		spec  Spec
		event string
		body  []byte
	}{
		{"push event", s, "push", fjPayload("opened", fjWeb, []string{"agent"}, nil)},
		{"no event", s, "", fjPayload("opened", fjWeb, []string{"agent"}, nil)},
		{"closed", s, "issues", fjPayload("closed", fjWeb, []string{"agent"}, nil)},
		{"edited", s, "issues", fjPayload("edited", fjWeb, []string{"agent"}, nil)},
		{"no label", s, "issues", fjPayload("label_updated", fjWeb, []string{"bug"}, nil)},
		{"repo filter", repo, "issues", fjPayload("opened", fjWeb, []string{"agent"}, nil)},
		{"other host", s, "issues", fjPayload("opened", "https://git.acme.com/acme/web", []string{"agent"}, nil)},
		{"url not the repo's", s, "issues", badURL},
		{"http repo", s, "issues", fjPayload("opened", "http://codeberg.org/acme/web", []string{"agent"}, nil)},
		{"assigned to another", as, "issues", fjPayload("assigned", fjWeb, nil, []string{"someone"})},
		{"not json", s, "issues", []byte("nope")},
	}
	for _, c := range cases {
		tk, why := MatchForgejo(c.spec, c.event, c.body)
		if tk != nil {
			t.Errorf("%s: fired %+v", c.name, tk)
		}
		if why == "" {
			t.Errorf("%s: ignored without a reason", c.name)
		}
	}
}

func TestTicketLineForgejo(t *testing.T) {
	g := &Ticket{Source: SourceForgejoIssues, Where: "acme/web", Ref: "#7", URL: fjWeb + "/issues/7", Title: "t"}
	if l := g.Line(); !strings.Contains(l, "ticket from Forgejo Issues") || !strings.Contains(l, "acme/web#7") || g.Summary() != "forgejo acme/web#7" {
		t.Fatalf("forgejo line %q summary %q", l, g.Summary())
	}
}

func newForgejoFixture(t *testing.T) *handlerFixture {
	t.Helper()
	f := newFixture(t)
	f.now = linNow
	f.h.Secret = func(name string) ([]byte, bool) {
		if name == "fj" || name == "fj-gitea" {
			return f.secret, true
		}
		return nil, false
	}
	f.h.Spec = func(name string) (Spec, bool) {
		if name == "fj" || name == "fj-gitea" {
			return Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org"}, true
		}
		return Spec{}, false
	}
	return f
}

func TestForgejoHTTPSignature(t *testing.T) {
	f := newForgejoFixture(t)
	body := fjPayload("opened", fjWeb, []string{"agent"}, nil)
	for name, hdr := range map[string]map[string]string{
		"bad signature": {ForgejoSignatureHeader: linearSig([]byte("other"), body), ForgejoEventHeader: "issues"},
		"rysh header":   {SignatureHeader: Sign(f.secret, body), ForgejoEventHeader: "issues"},
		"github header": {GitHubSignatureHeader: Sign(f.secret, body), ForgejoEventHeader: "issues"},
		"no auth":       {ForgejoEventHeader: "issues"},
	} {
		if rec := f.post(t, "/t/fj", body, hdr); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", name, rec.Code)
		}
	}
	rec := f.post(t, "/t/fj", body, map[string]string{ForgejoSignatureHeader: linearSig(f.secret, body), ForgejoEventHeader: "issues", ForgejoDeliveryHeader: "f-1"})
	if rec.Code != http.StatusAccepted || f.firer.count() != 1 || f.firer.calls[0].Ticket == nil || f.firer.calls[0].DeliveryID != "f-1" {
		t.Fatalf("forgejo headers: %d %s", rec.Code, rec.Body)
	}
	// Gitea and older Forgejo send the X-Gitea-* names (another trigger: the
	// first one is inside its rate limit).
	rec = f.post(t, "/t/fj-gitea", body, map[string]string{GiteaSignatureHeader: linearSig(f.secret, body), GiteaEventHeader: "issues", GiteaDeliveryHeader: "g-1"})
	if rec.Code != http.StatusAccepted || f.firer.count() != 2 || f.firer.calls[1].DeliveryID != "g-1" {
		t.Fatalf("gitea headers: %d %s", rec.Code, rec.Body)
	}
}

var fjToken = []byte("synthetic-forgejo-value")

func TestReplyForgejoComment(t *testing.T) {
	f := newFakeTracker(t, nil)
	s := Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org", ReplyToken: "FJ_TOKEN"}
	ref := TicketRef{Source: SourceForgejoIssues, Where: "acme/web", Ref: "#7", URL: fjWeb + "/issues/7"}
	sum, err := f.reporter().Send(context.Background(), s, ref, fjToken, Reply{PR: prURL})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	reqs := f.requests()
	if len(reqs) != 1 || reqs[0].Method != "POST" || reqs[0].Path != "/api/v1/repos/acme/web/issues/7/comments" {
		t.Fatalf("requests = %+v", reqs)
	}
	if reqs[0].Auth != "token "+string(fjToken) || reqs[0].Token != "" {
		t.Error("Forgejo request does not carry the token as Authorization: token")
	}
	if !strings.Contains(bodyText(reqs[0]), prURL) || !strings.Contains(sum, "comment posted") {
		t.Errorf("body %q summary %q", bodyText(reqs[0]), sum)
	}
	if got := defaultReplyBase(SourceForgejoIssues, "Git.Acme.com"); got != "https://git.acme.com" {
		t.Errorf("reply base = %q", got)
	}
}

func TestReplyForgejoRefusesTicketOnAnotherHost(t *testing.T) {
	f := newFakeTracker(t, nil)
	s := Spec{Source: SourceForgejoIssues, Label: "agent", Site: "codeberg.org", ReplyToken: "FJ_TOKEN"}
	for name, ref := range map[string]TicketRef{
		"other host": {Source: SourceForgejoIssues, Where: "acme/web", Ref: "#7", URL: "https://git.acme.com/acme/web/issues/7"},
		"bad repo":   {Source: SourceForgejoIssues, Where: "acme/../x", Ref: "#7", URL: fjWeb + "/issues/7"},
	} {
		if _, err := f.reporter().Send(context.Background(), s, ref, fjToken, Reply{}); err == nil {
			t.Errorf("%s: replied", name)
		}
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests sent", n)
	}
}
