// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/trigger"
)

func TestTriggerAddJiraAndGitLab(t *testing.T) {
	w := newTicketTriggerWorkspace(t)
	out := triggerCmd(w, `trigger add jira-eng --source jira --site acme.atlassian.net --project ENG --label agent @fixer fix it`)
	if !strings.Contains(out, `added "jira-eng"`) || !strings.Contains(out, "Jira") {
		t.Fatalf("jira add: %q", out)
	}
	spec, ok := trigger.ReadSpec(w.triggerDir(), "jira-eng")
	if !ok || spec.Site != "acme.atlassian.net" || spec.Project != "ENG" {
		t.Fatalf("jira spec = %+v", spec)
	}
	out = triggerCmd(w, `trigger add gl --source gitlab-issues --label agent --repo acme/platform/web --auth signed fix it`)
	if !strings.Contains(out, `added "gl"`) || !strings.Contains(out, "GitLab") || !strings.Contains(out, "signed") {
		t.Fatalf("gitlab add: %q", out)
	}
	spec, ok = trigger.ReadSpec(w.triggerDir(), "gl")
	if !ok || spec.Auth != trigger.AuthSigned || spec.Repo != "acme/platform/web" {
		t.Fatalf("gitlab spec = %+v", spec)
	}
	out = triggerCmd(w, `trigger add gl-tok --source gitlab-issues --label agent --secret-from LINEAR_WEBHOOK_SECRET fix it`)
	if !strings.Contains(out, `added "gl-tok"`) || strings.Contains(out, syntheticLinearSecret) {
		t.Fatalf("gitlab token add: %q", out)
	}
	if got, _ := trigger.ReadSecret(w.triggerDir(), "gl-tok"); string(got) != syntheticLinearSecret {
		t.Fatal("--secret-from not imported for gitlab")
	}
	show := triggerCmd(w, `trigger show gl-tok`)
	if !strings.Contains(show, "Secret token") || strings.Contains(show, syntheticLinearSecret) {
		t.Fatalf("gitlab show: %q", show)
	}
}

func TestTriggerAddJiraGitLabRefusals(t *testing.T) {
	w := newTicketTriggerWorkspace(t)
	for _, cmd := range []string{
		`trigger add j1 --source jira --label agent fix`,                                    // no site
		`trigger add j2 --source jira --site https://acme.atlassian.net --label agent fix`,  // scheme
		`trigger add j3 --source jira --site acme.atlassian.net fix`,                        // no label
		`trigger add g1 --source gitlab-issues fix`,                                         // no label
		`trigger add g2 --source gitlab-issues --label agent --auth none fix`,               // bad auth
		`trigger add g3 --source gitlab-issues --label agent --site https://gitlab.com fix`, // site is a host, no scheme
		`trigger add x1 --site acme.atlassian.net fix`,                                      // no source
	} {
		out := triggerCmd(w, cmd)
		if !strings.Contains(out, "[trigger]") || strings.Contains(out, "added") {
			t.Errorf("%q was not refused: %q", cmd, out)
		}
	}
	if n := len(w.triggers.state.Triggers); n != 0 {
		t.Fatalf("refused adds left %d trigger(s)", n)
	}
}
