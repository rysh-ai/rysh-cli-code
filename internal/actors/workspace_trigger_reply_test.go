// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/trigger"
)

const (
	syntheticGitHubWrite = "synthetic-github-write-value"
	syntheticLinearKey   = "synthetic-linear-api-value"
)

// fakeReplier records replies instead of calling a tracker.
type fakeReplier struct {
	mu    sync.Mutex
	calls []fakeReply
	sum   string
	err   error
}

type fakeReply struct {
	spec  trigger.Spec
	ref   trigger.TicketRef
	token string
	rep   trigger.Reply
}

func (f *fakeReplier) Send(_ context.Context, s trigger.Spec, ref trigger.TicketRef, token []byte, rep trigger.Reply) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeReply{spec: s, ref: ref, token: string(token), rep: rep})
	return f.sum, f.err
}

func (f *fakeReplier) got() []fakeReply {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeReply(nil), f.calls...)
}

// newReplyWorkspace has write tokens in the secret store, a fake replier, and
// catches the reply result instead of sending it to the mailbox.
func newReplyWorkspace(t *testing.T) (*WorkspaceActor, *fakeReplier, chan *triggerReplyMsg) {
	t.Helper()
	w := newTriggerWorkspace(t)
	scope, _ := w.secretWorkspaceScope()
	w.secrets = newSecretStore(nil, map[string]map[string]string{scope: {
		"LINEAR_WEBHOOK_SECRET": syntheticLinearSecret,
		"LINEAR_API_KEY":        syntheticLinearKey,
		"GH_ISSUES_TOKEN":       syntheticGitHubWrite,
	}})
	f := &fakeReplier{sum: "comment posted"}
	w.triggerReplier = f
	done := make(chan *triggerReplyMsg, 4)
	w.triggerReplySend = func(m *triggerReplyMsg) { done <- m }
	return w, f, done
}

func fireTicket(t *testing.T, w *WorkspaceActor, name string, tk *trigger.Ticket) {
	t.Helper()
	if res := w.handleTriggerFire(nil, trigger.FireRequest{Name: name, Ticket: tk}); res.Status != cron.StatusOK {
		t.Fatalf("fire %s: %s (%s)", name, res.Status, res.Note)
	}
}

func waitReply(t *testing.T, w *WorkspaceActor, done chan *triggerReplyMsg) {
	t.Helper()
	select {
	case m := <-done:
		w.handleTriggerReplyMsg(m)
	case <-time.After(5 * time.Second):
		t.Fatal("no reply result")
	}
}

var ghTicket = &trigger.Ticket{Source: trigger.SourceGitHubIssues, Where: "acme/web", Ref: "#12",
	URL: "https://github.com/acme/web/issues/12", Title: "Login 500s", Labels: []string{"agent"}}

func linTicket(n string) *trigger.Ticket {
	return &trigger.Ticket{Source: trigger.SourceLinear, Where: "ENG", Ref: "ENG-" + n,
		URL: "https://linear.app/acme/issue/ENG-" + n, Title: "t"}
}

func TestTriggerAddReplyTokenByName(t *testing.T) {
	w, _, _ := newReplyWorkspace(t)
	out := triggerCmd(w, `trigger add lin --source linear --label agent --secret-from LINEAR_WEBHOOK_SECRET --reply-token LINEAR_API_KEY --done-state "In Review" @fixer go`)
	if !strings.Contains(out, `added "lin"`) {
		t.Fatalf("add: %q", out)
	}
	spec, _ := trigger.ReadSpec(w.triggerDir(), "lin")
	if spec.ReplyToken != "LINEAR_API_KEY" || spec.DoneState != "In Review" {
		t.Fatalf("spec = %+v", spec)
	}
	show := triggerCmd(w, `trigger show lin`)
	if !strings.Contains(show, "LINEAR_API_KEY") || !strings.Contains(show, "In Review") || !strings.Contains(show, "##trigger done lin") {
		t.Errorf("show does not name the reply token, done state and done command:\n%s", show)
	}
	for name, text := range map[string]string{"add": out, "show": show} {
		if strings.Contains(text, syntheticLinearKey) {
			t.Errorf("%s output carries the token value", name)
		}
	}
}

func TestTriggerAddReplyRefusals(t *testing.T) {
	w, _, _ := newReplyWorkspace(t)
	for _, cmd := range []string{
		`trigger add r1 --source github-issues --label agent --reply-token MISSING @fixer go`,
		`trigger add r2 --source github-issues --label agent --reply-token GH_ISSUES_TOKEN --done-state closed @fixer go`,
		`trigger add r3 --source linear --label agent --secret-from LINEAR_WEBHOOK_SECRET --done-state Done @fixer go`,
		`trigger add r4 --reply-token GH_ISSUES_TOKEN @fixer go`,
	} {
		if out := triggerCmd(w, cmd); strings.Contains(out, "added") {
			t.Errorf("%q was not refused: %q", cmd, out)
		}
	}
	if n := len(w.triggers.state.Triggers); n != 0 {
		t.Fatalf("refused adds left %d trigger(s)", n)
	}
}

func TestTriggerFireRemembersTicket(t *testing.T) {
	w, _, _ := newReplyWorkspace(t)
	addTrigger(t, w, `trigger add gh --source github-issues --label agent --reply-token GH_ISSUES_TOKEN fix it`)
	fireTicket(t, w, "gh", ghTicket)
	tr := w.findTrigger("gh")
	if r, ok := tr.FindTicket(""); !ok || r.Ref != "#12" || r.Where != "acme/web" {
		t.Fatalf("remembered = %+v %v", r, ok)
	}
	tk13 := &trigger.Ticket{Source: trigger.SourceGitHubIssues, Where: "acme/web", Ref: "#13", URL: "https://github.com/acme/web/issues/13"}
	w.policy = blockedPolicy()
	if res := w.handleTriggerFire(nil, trigger.FireRequest{Name: "gh", Ticket: tk13}); res.Status != cron.StatusBlocked {
		t.Fatalf("blocked fire status = %q", res.Status)
	}
	triggerCmd(w, `trigger disable gh`)
	w.handleTriggerFire(nil, trigger.FireRequest{Name: "gh", Ticket: tk13})
	if _, ok := tr.FindTicket("#13"); ok {
		t.Error("a blocked or skipped fire was remembered")
	}
}

func TestTriggerDoneSendsReplyAndRecordsIt(t *testing.T) {
	w, f, done := newReplyWorkspace(t)
	addTrigger(t, w, `trigger add lin --source linear --label agent --secret-from LINEAR_WEBHOOK_SECRET --reply-token LINEAR_API_KEY --done-state Done @fixer go`)
	fireTicket(t, w, "lin", linTicket("7"))
	fireTicket(t, w, "lin", linTicket("12"))
	f.sum = "comment posted · state -> Done"

	out := triggerCmd(w, `trigger done lin --ticket ENG-7 --pr https://github.com/acme/web/pull/9 --state -- fixed the timeout`)
	if !strings.Contains(out, "ENG-7") || strings.Contains(out, syntheticLinearKey) {
		t.Fatalf("done: %q", out)
	}
	waitReply(t, w, done)
	calls := f.got()
	if len(calls) != 1 {
		t.Fatalf("replier calls = %d", len(calls))
	}
	c := calls[0]
	if c.ref.Ref != "ENG-7" || c.token != syntheticLinearKey || c.spec.DoneState != "Done" {
		t.Errorf("call = ref %s spec %+v (token from the store: %v)", c.ref.Ref, c.spec, c.token == syntheticLinearKey)
	}
	if c.rep.PR != "https://github.com/acme/web/pull/9" || !c.rep.State || c.rep.Note != "fixed the timeout" {
		t.Errorf("reply = %+v", c.rep)
	}
	tr := w.findTrigger("lin")
	last := tr.Runs[len(tr.Runs)-1]
	if last.Status != cron.StatusOK || !strings.Contains(last.Note, "reply ENG-7") || !strings.Contains(last.Note, "state -> Done") {
		t.Errorf("run record = %+v", last)
	}
	if logs := triggerCmd(w, `trigger logs lin`); !strings.Contains(logs, "reply ENG-7") || strings.Contains(logs, syntheticLinearKey) {
		t.Errorf("logs: %q", logs)
	}

	// No --ticket: the newest fired ticket.
	triggerCmd(w, `trigger done lin`)
	waitReply(t, w, done)
	if calls := f.got(); calls[1].ref.Ref != "ENG-12" || calls[1].rep.State {
		t.Errorf("default ticket = %s, state %v", calls[1].ref.Ref, calls[1].rep.State)
	}
}

func TestTriggerDoneRecordsFailure(t *testing.T) {
	w, f, done := newReplyWorkspace(t)
	addTrigger(t, w, `trigger add gh --source github-issues --label agent --reply-token GH_ISSUES_TOKEN fix it`)
	fireTicket(t, w, "gh", ghTicket)
	f.sum, f.err = "", errors.New("comment: HTTP 401")
	triggerCmd(w, `trigger done gh`)
	waitReply(t, w, done)
	tr := w.findTrigger("gh")
	last := tr.Runs[len(tr.Runs)-1]
	if last.Status != cron.StatusError || !strings.Contains(last.Note, "reply #12 failed: comment: HTTP 401") {
		t.Errorf("run record = %+v", last)
	}
}

func TestTriggerDoneRefusals(t *testing.T) {
	w, f, done := newReplyWorkspace(t)
	addTrigger(t, w, `trigger add gh --source github-issues --label agent --reply-token GH_ISSUES_TOKEN fix it`)
	addTrigger(t, w, `trigger add gh-quiet --source github-issues --label agent fix it`)
	addTrigger(t, w, `trigger add gh-new --source github-issues --label agent --reply-token GH_ISSUES_TOKEN fix it`)
	addTrigger(t, w, `trigger add plain nightly check`)
	fireTicket(t, w, "gh-quiet", ghTicket)
	fireTicket(t, w, "gh", ghTicket)
	for _, cmd := range []string{
		`trigger done`,                    // no name
		`trigger done nope`,               // unknown trigger
		`trigger done plain`,              // not a ticket trigger
		`trigger done gh-quiet`,           // no --reply-token
		`trigger done gh-new`,             // never fired
		`trigger done gh --ticket #99`,    // not a fired ticket
		`trigger done gh --pr http://x/1`, // not https
		`trigger done gh --state`,         // GitHub has no state move
		`trigger done gh --bogus`,         // unknown flag
	} {
		out := triggerCmd(w, cmd)
		if !strings.Contains(out, "[trigger]") || strings.Contains(out, "sending") {
			t.Errorf("%q was not refused: %q", cmd, out)
		}
	}
	scope, _ := w.secretWorkspaceScope()
	w.secrets = newSecretStore(nil, map[string]map[string]string{scope: {}})
	if out := triggerCmd(w, `trigger done gh`); !strings.Contains(out, "GH_ISSUES_TOKEN") || strings.Contains(out, "sending") {
		t.Errorf("a missing token was not refused by name: %q", out)
	}
	select {
	case <-done:
		t.Error("a refused done sent a reply")
	default:
	}
	if n := len(f.got()); n != 0 {
		t.Errorf("replier called %d times by refused dones", n)
	}
}
