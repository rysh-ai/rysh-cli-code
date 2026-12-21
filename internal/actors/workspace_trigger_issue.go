// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"fmt"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
	"github.com/rysh-ai/rysh-cli-code/internal/trigger"
)

// triggerFiler files a new issue; *trigger.Reporter in production.
type triggerFiler interface {
	File(ctx context.Context, s trigger.Spec, token []byte, is trigger.Issue) (trigger.FiledIssue, error)
}

// triggerIssueKind is the run word of a filed issue in ##trigger logs.
const triggerIssueKind = "issue"

// triggerIssue is ##trigger issue (ISSUE-FILE): an agent files a new issue in
// the repo (GitHub) or team (Linear) its trigger is pinned to, with the
// trigger's write token. The title and body are redacted like other outbound
// text; every refusal happens before the token is read; filing shares the
// progress-note limit; the outcome comes back as a run of the trigger.
func (w *WorkspaceActor) triggerIssue(out *strings.Builder, argstr string) {
	usage := `##trigger issue <name> --title "<title>" [-- <body>]`
	refuse := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		fmt.Fprintf(out, "\n[trigger] %s\n", msg)
		w.failRysh("%s", msg)
	}
	name, rest := nextToken(argstr)
	if name == "" {
		ryshWriter(out).UsageLineIn("trigger", usage)
		w.failRyshUsage("usage: %s", usage)
		return
	}
	var is trigger.Issue
	titled := false
flags:
	for {
		flag, after := nextToken(rest)
		switch flag {
		case "":
			break flags
		case "--title":
			is.Title, rest = nextQuotedToken(after)
			titled = true
		case "--":
			is.Body = after
			break flags
		default:
			refuse("unknown %q — usage: %s (the body goes after --)", flag, usage)
			return
		}
	}
	if !titled {
		refuse("--title is needed — usage: %s", usage)
		return
	}
	t := w.findTrigger(name)
	if t == nil {
		refuse("no trigger named %q", name)
		return
	}
	spec, ok := trigger.ReadSpec(w.triggerDir(), name)
	if t.Spec == nil || !ok {
		refuse("%q is not a ticket trigger", name)
		return
	}
	known := w.mcpRedactKnown()
	is.Title, is.Body = tools.RedactSecrets(is.Title, known), tools.RedactSecrets(is.Body, known)
	if err := trigger.CheckIssue(spec, is); err != nil {
		refuse("%v", err)
		return
	}
	where := spec.IssueWhere()
	if err := w.triggerReplyLimit.Allow(name+" "+triggerIssueKind, w.cronClock()); err != nil {
		t.RecordRun(cron.Run{At: w.cronClock(), Status: cron.StatusSkipped, Note: truncateCron(triggerIssueKind+" in "+where+": "+err.Error(), 200)})
		w.triggerPersist()
		refuse("%v", err)
		return
	}
	token, err := w.triggerSecretFrom(t.Target, spec.ReplyToken)
	if err != nil {
		refuse("write token: %v", err)
		return
	}
	w.triggerSendIssue(name, where, spec, token, is)
	fmt.Fprintf(out, "\n[trigger] filing an issue in %s — ##trigger logs %s shows the result\n", where, name)
}

// triggerSendIssue files is off the mailbox; the outcome comes back as a
// triggerReplyMsg of kind issue.
func (w *WorkspaceActor) triggerSendIssue(name, where string, spec trigger.Spec, token []byte, is trigger.Issue) {
	filer := w.triggerFiler
	if filer == nil {
		filer = trigger.NewReporter()
	}
	send := w.triggerReplySend
	if send == nil {
		self, system := w.selfPID, w.actorSystem
		send = func(m *triggerReplyMsg) {
			if self != nil && system != nil {
				system.Root.Send(self, m)
			}
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), triggerReplyTimeout)
		defer cancel()
		filed, err := filer.File(ctx, spec, token, is)
		m := &triggerReplyMsg{name: name, kind: triggerIssueKind, ref: "in " + where, err: err}
		if err == nil {
			m.ref, m.summary = filed.Ref, "filed in "+where
			if filed.URL != "" {
				m.summary += " " + filed.URL
			}
		}
		send(m)
	}()
}
