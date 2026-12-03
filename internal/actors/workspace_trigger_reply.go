// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/trigger"
)

// triggerReplyTimeout bounds one ##trigger done: a comment and, for Linear and
// Jira, the state lookup and move.
const triggerReplyTimeout = 45 * time.Second

// triggerReplier posts a reply on a ticket; *trigger.Reporter in production.
type triggerReplier interface {
	Send(ctx context.Context, s trigger.Spec, ref trigger.TicketRef, token []byte, rep trigger.Reply) (string, error)
}

// triggerReplyMsg carries a finished reply back into the mailbox.
type triggerReplyMsg struct {
	name, ref string
	kind      string // trigger.KindDone, KindProgress or KindStart
	summary   string // what was done, also when a later step failed
	err       error
}

// handleTriggerReplyMsg records a reply's outcome as a run of its trigger.
func (w *WorkspaceActor) handleTriggerReplyMsg(m *triggerReplyMsg) {
	t := w.findTrigger(m.name)
	if t == nil {
		return
	}
	word := "reply"
	if m.kind != trigger.KindDone {
		word = m.kind
	}
	run := cron.Run{At: w.cronClock(), Status: cron.StatusOK, Note: word + " " + m.ref + ": " + m.summary}
	switch {
	case m.err != nil && m.summary != "":
		run.Status, run.Note = cron.StatusError, word+" "+m.ref+": "+m.summary+" · then failed: "+m.err.Error()
	case m.err != nil:
		run.Status, run.Note = cron.StatusError, word+" "+m.ref+" failed: "+m.err.Error()
	}
	run.Note = truncateCron(run.Note, 200)
	t.RecordRun(run)
	w.triggerPersist()
}

// triggerDone answers a fired ticket: a comment with the PR link and note,
// and for Linear/Jira optionally the state move.
func (w *WorkspaceActor) triggerDone(out *strings.Builder, argstr string) {
	w.triggerReply(out, argstr, trigger.KindDone)
}

// triggerProgress posts a progress note on a fired ticket (SC-E5): the same
// path as done, its own first line, never a state move, rate-limited.
func (w *WorkspaceActor) triggerProgress(out *strings.Builder, argstr string) {
	w.triggerReply(out, argstr, trigger.KindProgress)
}

// triggerReply is ##trigger done and progress. Every refusal happens here,
// before the token is read; the requests run off the mailbox and their
// outcome comes back as a triggerReplyMsg.
func (w *WorkspaceActor) triggerReply(out *strings.Builder, argstr string, kind string) {
	usage := "##trigger done <name> [--ticket <ref>] [--pr <https url>] [--state] [-- <note>]"
	if kind == trigger.KindProgress {
		usage = "##trigger progress <name> [--ticket <ref>] [--pr <https url>] [-- <note>]"
	}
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
	var ticket string
	rep := trigger.Reply{Kind: kind}
flags:
	for {
		flag, after := nextToken(rest)
		switch flag {
		case "":
			break flags
		case "--ticket":
			ticket, rest = nextToken(after)
		case "--pr":
			rep.PR, rest = nextToken(after)
		case "--state":
			rep.State, rest = true, after
		case "--":
			rep.Note = after
			break flags
		default:
			refuse("unknown %q — usage: %s (the note goes after --)", flag, usage)
			return
		}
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
	if spec.ReplyToken == "" {
		refuse("%q has no write token: rm it and add it again with --reply-token <##secret NAME>", name)
		return
	}
	ref, ok := t.FindTicket(ticket)
	if !ok {
		if ticket == "" {
			refuse("%q has not fired for a ticket yet", name)
		} else {
			refuse("%q did not fire for ticket %s (it answers only its last %d)", name, ticket, len(t.Tickets))
		}
		return
	}
	if err := trigger.CheckReply(spec, ref, rep); err != nil {
		refuse("%v", err)
		return
	}
	token, err := w.triggerSecretFrom(t.Target, spec.ReplyToken)
	if err != nil {
		refuse("reply token: %v", err)
		return
	}
	if kind != trigger.KindDone {
		if err := w.triggerReplyLimit.Allow(name+" "+ref.Ref, w.cronClock()); err != nil {
			t.RecordRun(cron.Run{At: w.cronClock(), Status: cron.StatusSkipped, Note: truncateCron(kind+" "+ref.Ref+": "+err.Error(), 200)})
			w.triggerPersist()
			refuse("%v", err)
			return
		}
	}
	w.triggerSendReply(name, spec, ref, token, rep)
	fmt.Fprintf(out, "\n[trigger] sending the %s to %s %s — ##trigger logs %s shows the result\n", replyWord(kind), ref.Where, ref.Ref, name)
}

func replyWord(kind string) string {
	if kind == trigger.KindDone {
		return "reply"
	}
	return kind + " note"
}

// triggerSendReply posts rep off the mailbox; the outcome comes back as a
// triggerReplyMsg.
func (w *WorkspaceActor) triggerSendReply(name string, spec trigger.Spec, ref trigger.TicketRef, token []byte, rep trigger.Reply) {
	replier := w.triggerReplier
	if replier == nil {
		replier = trigger.NewReporter()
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
		sum, err := replier.Send(ctx, spec, ref, token, rep)
		send(&triggerReplyMsg{name: name, kind: rep.Kind, ref: ref.Ref, summary: sum, err: err})
	}()
}

// triggerAck posts the --ack start note for a ticket the trigger just fired
// for. A missing token or the limit only logs: the fire itself stands.
func (w *WorkspaceActor) triggerAck(t *trigger.Trigger, ref trigger.TicketRef) {
	spec, ok := trigger.ReadSpec(w.triggerDir(), t.Name)
	if !ok || !spec.Ack || spec.ReplyToken == "" {
		return
	}
	rep := trigger.Reply{Kind: trigger.KindStart}
	err := trigger.CheckReply(spec, ref, rep)
	if err == nil {
		err = w.triggerReplyLimit.Allow(t.Name+" "+ref.Ref, w.cronClock())
	}
	var token []byte
	if err == nil {
		token, err = w.triggerSecretFrom(t.Target, spec.ReplyToken)
	}
	if err != nil {
		t.RecordRun(cron.Run{At: w.cronClock(), Status: cron.StatusSkipped, Note: truncateCron("start "+ref.Ref+": "+err.Error(), 200)})
		return
	}
	w.triggerSendReply(t.Name, spec, ref, token, rep)
}
