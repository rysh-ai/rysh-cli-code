// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/trigger"
)

// fakeFiler records filed issues instead of calling a tracker.
type fakeFiler struct {
	mu    sync.Mutex
	calls []fakeFiled
	err   error
}

type fakeFiled struct {
	spec  trigger.Spec
	token string
	is    trigger.Issue
}

func (f *fakeFiler) File(_ context.Context, s trigger.Spec, token []byte, is trigger.Issue) (trigger.FiledIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeFiled{spec: s, token: string(token), is: is})
	if f.err != nil {
		return trigger.FiledIssue{}, f.err
	}
	return trigger.FiledIssue{Ref: "#7", URL: "https://github.com/acme/web/issues/7"}, nil
}

func (f *fakeFiler) got() []fakeFiled {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeFiled(nil), f.calls...)
}

func newIssueWorkspace(t *testing.T) (*WorkspaceActor, *fakeFiler, chan *triggerReplyMsg) {
	t.Helper()
	w, _, done := newReplyWorkspace(t)
	f := &fakeFiler{}
	w.triggerFiler = f
	return w, f, done
}

// ISSUE-FILE: an agent files an issue in the repo its trigger is pinned to,
// with the trigger's write token; the text is redacted like other outbound
// text, and the result is a run of the trigger.
func TestTriggerIssueFilesInThePinnedRepo(t *testing.T) {
	w, f, done := newIssueWorkspace(t)
	if out := triggerCmd(w, `trigger add gh --source github-issues --label agent --repo acme/web --reply-token GH_ISSUES_TOKEN @fixer fix it`); !strings.Contains(out, `added "gh"`) {
		t.Fatalf("add: %q", out)
	}
	out := triggerCmd(w, `trigger issue gh --title "Export fails with `+syntheticGitHubWrite+`" -- found while fixing #12; the key was `+syntheticGitHubWrite)
	if !strings.Contains(out, "acme/web") {
		t.Errorf("issue output does not name the repo: %q", out)
	}
	if strings.Contains(out, syntheticGitHubWrite) {
		t.Errorf("issue output carries the token value")
	}
	waitReply(t, w, done)
	calls := f.got()
	if len(calls) != 1 {
		t.Fatalf("filed %d issues, want 1", len(calls))
	}
	c := calls[0]
	if c.spec.Repo != "acme/web" || c.token != syntheticGitHubWrite {
		t.Errorf("filed with repo %q (token ok %v)", c.spec.Repo, c.token == syntheticGitHubWrite)
	}
	if strings.Contains(c.is.Title, syntheticGitHubWrite) || strings.Contains(c.is.Body, syntheticGitHubWrite) {
		t.Errorf("issue text carries a registered secret value: not redacted")
	}
	if !strings.Contains(c.is.Title, "Export fails") || !strings.Contains(c.is.Body, "found while fixing #12") {
		t.Errorf("issue text lost its words: %q / %q", c.is.Title, c.is.Body)
	}
	tr := w.findTrigger("gh")
	if tr == nil || len(tr.Runs) == 0 {
		t.Fatal("no run recorded")
	}
	last := tr.Runs[len(tr.Runs)-1]
	if last.Status != cron.StatusOK || !strings.Contains(last.Note, "issue") || !strings.Contains(last.Note, "#7") {
		t.Errorf("last run = %s %q", last.Status, last.Note)
	}
}

func TestTriggerIssueRefusals(t *testing.T) {
	w, f, _ := newIssueWorkspace(t)
	for _, add := range []string{
		`trigger add pinned --source github-issues --label agent --repo acme/web --reply-token GH_ISSUES_TOKEN @fixer fix it`,
		`trigger add anyrepo --source github-issues --label agent --reply-token GH_ISSUES_TOKEN @fixer fix it`,
		`trigger add notoken --source github-issues --label agent --repo acme/web @fixer fix it`,
		`trigger add loop --source linear --on create --team ENG --secret-from LINEAR_WEBHOOK_SECRET --reply-token LINEAR_API_KEY @fixer fix it`,
	} {
		if out := triggerCmd(w, add); !strings.Contains(out, "added") {
			t.Fatalf("add: %q", out)
		}
	}
	for _, c := range []struct{ cmd, want string }{
		{`trigger issue`, "usage"},
		{`trigger issue nosuch --title t`, "no trigger"},
		{`trigger issue pinned`, "--title"},
		{`trigger issue pinned -- body only`, "--title"},
		{`trigger issue pinned --title t --label x`, "unknown"},
		{`trigger issue anyrepo --title t`, "--repo"},
		{`trigger issue notoken --title t`, "token"},
		// The agent cannot pick the repo or team (security-lead-rysh-code ISSUE-FILE point 4).
		{`trigger issue pinned --repo acme/other --title t`, "unknown"},
		{`trigger issue pinned --title t --repo acme/other`, "unknown"},
		{`trigger issue pinned --team OPS --title t`, "unknown"},
		{`trigger issue pinned --where acme/other --title t`, "unknown"},
		{`trigger issue loop --title t`, "fire"},
	} {
		out := triggerCmd(w, c.cmd)
		if !strings.Contains(out, c.want) {
			t.Errorf("%s: output %q does not name %q", c.cmd, out, c.want)
		}
	}
	if n := len(f.got()); n != 0 {
		t.Errorf("refused commands filed %d issues", n)
	}
}

// Filing is rate-limited per trigger like progress notes: an agent in a loop
// cannot flood the tracker.
func TestTriggerIssueRateLimited(t *testing.T) {
	w, f, done := newIssueWorkspace(t)
	triggerCmd(w, `trigger add gh --source github-issues --label agent --repo acme/web --reply-token GH_ISSUES_TOKEN @fixer fix it`)
	limited := false
	for i := 0; i < 20; i++ {
		out := triggerCmd(w, `trigger issue gh --title t`)
		if strings.Contains(out, "filing") {
			waitReply(t, w, done)
			continue
		}
		limited = true
		break
	}
	if !limited {
		t.Fatalf("20 issues in a row were all filed (%d calls); want the limit", len(f.got()))
	}
}

// Redaction does not depend on the repo (security-lead-rysh-code ISSUE-FILE
// point 3): a body over the cap with a registered secret value near its end
// is redacted before it is capped, so the value cannot survive a cut.
func TestTriggerIssueRedactsBeforeTheCap(t *testing.T) {
	w, f, done := newIssueWorkspace(t)
	triggerCmd(w, `trigger add gh --source github-issues --label agent --repo acme/web --reply-token GH_ISSUES_TOKEN @fixer fix it`)
	body := strings.Repeat("x ", 4000) + syntheticGitHubWrite + " end"
	if out := triggerCmd(w, `trigger issue gh --title t -- `+body); !strings.Contains(out, "filing") {
		t.Fatalf("issue: %q", out)
	}
	waitReply(t, w, done)
	calls := f.got()
	if len(calls) != 1 || strings.Contains(calls[0].is.Body, syntheticGitHubWrite) || strings.Contains(trigger.IssueBody(calls[0].is.Body), syntheticGitHubWrite) {
		t.Errorf("a registered value survived into the filed body")
	}
}
