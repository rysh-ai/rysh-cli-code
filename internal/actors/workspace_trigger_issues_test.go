// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/trigger"
)

// ISSUE-BROWSE: ##trigger issues lists the open issues of the ticket
// triggers' repositories (read with each one's --reply-token, off the
// mailbox); ##trigger assign assigns one to a trigger's --assignee.

type fakeIssueHost struct {
	mu      sync.Mutex
	lists   []fakeIssueCall
	assigns []fakeIssueCall
}

type fakeIssueCall struct {
	spec  trigger.Spec
	ref   string
	token string
}

func (f *fakeIssueHost) ListIssues(_ context.Context, s trigger.Spec, token []byte) ([]trigger.OpenIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists = append(f.lists, fakeIssueCall{spec: s, token: string(token)})
	return []trigger.OpenIssue{{Source: s.Source, Where: s.Repo, Ref: "#12", URL: "https://github.com/" + s.Repo + "/issues/12", Title: "Login 500s"}}, nil
}

func (f *fakeIssueHost) Assign(_ context.Context, s trigger.Spec, ref string, token []byte) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.assigns = append(f.assigns, fakeIssueCall{spec: s, ref: ref, token: string(token)})
	return "assigned " + s.Repo + ref + " to " + s.Assignee, nil
}

func (f *fakeIssueHost) calls() (lists, assigns []fakeIssueCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeIssueCall(nil), f.lists...), append([]fakeIssueCall(nil), f.assigns...)
}

func newIssuesWorkspace(t *testing.T) (*WorkspaceActor, *fakeIssueHost, chan *triggerIssuesMsg, chan *triggerReplyMsg) {
	t.Helper()
	w, _, replies := newReplyWorkspace(t)
	f := &fakeIssueHost{}
	w.triggerIssueHost = f
	lists := make(chan *triggerIssuesMsg, 4)
	w.triggerIssuesSend = func(m *triggerIssuesMsg) { lists <- m }
	return w, f, lists, replies
}

type issuesJSON struct {
	Hosts []struct {
		Trigger    string `json:"trigger"`
		Source     string `json:"source"`
		Where      string `json:"where"`
		Assign     bool   `json:"assign"`
		Refreshing bool   `json:"refreshing"`
		Error      string `json:"error"`
	} `json:"hosts"`
	Issues []struct {
		Trigger string `json:"trigger"`
		trigger.OpenIssue
	} `json:"issues"`
}

func readIssues(t *testing.T, out string) issuesJSON {
	t.Helper()
	var v issuesJSON
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &v); err != nil {
		t.Fatalf("not JSON: %q", out)
	}
	return v
}

func TestTriggerIssuesListsOffTheMailbox(t *testing.T) {
	w, f, lists, _ := newIssuesWorkspace(t)
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	w.cronNow = func() time.Time { return now }
	triggerCmd(w, `trigger add gh --source github-issues --label agent --repo acme/web --reply-token GH_ISSUES_TOKEN @fixer go`)
	triggerCmd(w, `trigger add lin --source linear --label agent --secret-from LINEAR_WEBHOOK_SECRET @fixer go`)
	triggerCmd(w, `trigger add plain @fixer go`)

	first := readIssues(t, triggerCmd(w, `trigger issues --json`))
	if len(first.Hosts) != 1 || first.Hosts[0].Trigger != "gh" || !first.Hosts[0].Refreshing || len(first.Issues) != 0 {
		t.Fatalf("first answer = %+v; want gh refreshing, no issues yet (linear and plain triggers are not hosts)", first)
	}
	select {
	case m := <-lists:
		w.handleTriggerIssuesMsg(m)
	case <-time.After(5 * time.Second):
		t.Fatal("no list result")
	}
	out := triggerCmd(w, `trigger issues --json`)
	if strings.Contains(out, syntheticGitHubWrite) {
		t.Fatal("issues output carries the token value")
	}
	second := readIssues(t, out)
	if len(second.Issues) != 1 || second.Issues[0].Trigger != "gh" || second.Issues[0].Ref != "#12" || second.Hosts[0].Refreshing || second.Hosts[0].Assign {
		t.Fatalf("second answer = %+v", second)
	}
	got, _ := f.calls()
	if len(got) != 1 || got[0].token != syntheticGitHubWrite || got[0].spec.Repo != "acme/web" {
		t.Fatalf("list calls = %+v", got)
	}
	// A fresh list is served from the cache, and so is a --refresh inside
	// the cooldown: a read-only viewer cannot make the workspace call the
	// tracker on demand. After the cooldown --refresh reads again.
	triggerCmd(w, `trigger issues --json`)
	if v := readIssues(t, triggerCmd(w, `trigger issues --json --refresh`)); v.Hosts[0].Refreshing || len(v.Issues) != 1 {
		t.Errorf("--refresh inside the cooldown started a read: %+v", v)
	}
	if got, _ := f.calls(); len(got) != 1 {
		t.Errorf("cached list read again: %d calls", len(got))
	}
	now = now.Add(triggerIssuesRefreshMin)
	if again := readIssues(t, triggerCmd(w, `trigger issues --json --refresh`)); !again.Hosts[0].Refreshing {
		t.Errorf("--refresh did not start a read: %+v", again)
	}
}

func TestTriggerIssuesNeedsReadToken(t *testing.T) {
	w, f, _, _ := newIssuesWorkspace(t)
	triggerCmd(w, `trigger add gh --source github-issues --label agent --repo acme/web @fixer go`)
	v := readIssues(t, triggerCmd(w, `trigger issues --json`))
	if len(v.Hosts) != 1 || v.Hosts[0].Error == "" || v.Hosts[0].Refreshing {
		t.Fatalf("answer = %+v; want an error naming --reply-token and no read", v)
	}
	if got, _ := f.calls(); len(got) != 0 {
		t.Errorf("listed without a token: %+v", got)
	}
}

func TestTriggerAssignToRysh(t *testing.T) {
	w, f, _, replies := newIssuesWorkspace(t)
	triggerCmd(w, `trigger add gh --source github-issues --assignee rysh-bot --repo acme/web --reply-token GH_ISSUES_TOKEN @fixer go`)
	if v := readIssues(t, triggerCmd(w, `trigger issues --json`)); len(v.Hosts) != 1 || !v.Hosts[0].Assign {
		t.Fatalf("assignee trigger not marked assignable: %+v", v)
	}
	out := triggerCmd(w, `trigger assign gh #12 --json`)
	if strings.Contains(out, "[trigger]") || strings.Contains(out, syntheticGitHubWrite) {
		t.Fatalf("assign: %q", out)
	}
	waitReply(t, w, replies)
	_, got := f.calls()
	if len(got) != 1 || got[0].ref != "#12" || got[0].token != syntheticGitHubWrite || got[0].spec.Assignee != "rysh-bot" {
		t.Fatalf("assign calls = %+v", got)
	}
	if logs := triggerCmd(w, `trigger logs gh`); !strings.Contains(logs, "assign #12") {
		t.Errorf("assign not recorded as a run:\n%s", logs)
	}
}

func TestTriggerAssignRefusals(t *testing.T) {
	w, f, _, _ := newIssuesWorkspace(t)
	triggerCmd(w, `trigger add lbl --source github-issues --label agent --repo acme/web --reply-token GH_ISSUES_TOKEN @fixer go`)
	triggerCmd(w, `trigger add notok --source github-issues --assignee rysh-bot --repo acme/web @fixer go`)
	triggerCmd(w, `trigger add gh --source github-issues --assignee rysh-bot --repo acme/web --reply-token GH_ISSUES_TOKEN @fixer go`)
	for _, cmd := range []string{
		`trigger assign lbl #12 --json`,
		`trigger assign notok #12 --json`,
		`trigger assign gh 12 --json`,
		`trigger assign gh #0 --json`,
		`trigger assign nosuch #12 --json`,
		`trigger assign gh --json`,
	} {
		if out := triggerCmd(w, cmd); !strings.Contains(out, "[trigger]") {
			t.Errorf("%q not refused: %q", cmd, out)
		}
	}
	if _, got := f.calls(); len(got) != 0 {
		t.Errorf("assigned: %+v", got)
	}
}
