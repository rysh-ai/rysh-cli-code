// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/trigger"
)

func TestTriggerProgressPostsAndNeverMovesState(t *testing.T) {
	w, f, done := newReplyWorkspace(t)
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	w.cronNow = func() time.Time { return now }
	addTrigger(t, w, `trigger add lin --source linear --label agent --secret-from LINEAR_WEBHOOK_SECRET --reply-token LINEAR_API_KEY --done-state Done @fixer go`)
	fireTicket(t, w, "lin", linTicket("7"))

	out := triggerCmd(w, `trigger progress lin --pr https://github.com/acme/web/pull/9 -- tests written`)
	if !strings.Contains(out, "ENG-7") || strings.Contains(out, syntheticLinearKey) {
		t.Fatalf("progress: %q", out)
	}
	waitReply(t, w, done)
	calls := f.got()
	if len(calls) != 1 || calls[0].rep.Kind != trigger.KindProgress || calls[0].rep.State ||
		calls[0].rep.PR != "https://github.com/acme/web/pull/9" || calls[0].rep.Note != "tests written" {
		t.Fatalf("calls = %+v", calls)
	}
	tr := w.findTrigger("lin")
	if last := tr.Runs[len(tr.Runs)-1]; last.Status != cron.StatusOK || !strings.Contains(last.Note, "progress ENG-7") {
		t.Errorf("run record = %+v", last)
	}

	now = now.Add(2 * time.Minute)
	if out := triggerCmd(w, `trigger progress lin --state`); !strings.Contains(out, "[trigger]") || strings.Contains(out, "sending") {
		t.Errorf("progress --state was not refused: %q", out)
	}
	if n := len(f.got()); n != 1 {
		t.Errorf("a refused progress called the replier (%d calls)", n)
	}
}

func TestTriggerProgressRateLimitSparesDone(t *testing.T) {
	w, f, done := newReplyWorkspace(t)
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	w.cronNow = func() time.Time { return now }
	addTrigger(t, w, `trigger add gh --source github-issues --label agent --reply-token GH_ISSUES_TOKEN fix it`)
	fireTicket(t, w, "gh", ghTicket)

	triggerCmd(w, `trigger progress gh -- one`)
	waitReply(t, w, done)
	now = now.Add(10 * time.Second)
	if out := triggerCmd(w, `trigger progress gh -- two`); !strings.Contains(out, "[trigger]") || strings.Contains(out, "sending") {
		t.Errorf("a second progress within 60 s was not refused: %q", out)
	}
	triggerCmd(w, `trigger done gh -- finished`)
	waitReply(t, w, done)
	if n := len(f.got()); n != 2 {
		t.Fatalf("replier calls = %d, want progress + done", n)
	}
	tr := w.findTrigger("gh")
	found := false
	for _, r := range tr.Runs {
		if r.Status == cron.StatusSkipped && strings.Contains(r.Note, "limit") {
			found = true
		}
	}
	if !found {
		t.Error("the limited progress was not logged")
	}
}

func TestTriggerAckPostsStartNoteOnFire(t *testing.T) {
	w, f, done := newReplyWorkspace(t)
	if out := triggerCmd(w, `trigger add noack --source github-issues --label agent --ack fix it`); strings.Contains(out, "added") {
		t.Fatalf("--ack without --reply-token was not refused: %q", out)
	}
	addTrigger(t, w, `trigger add quiet --source github-issues --label agent --reply-token GH_ISSUES_TOKEN fix it`)
	addTrigger(t, w, `trigger add loud --source github-issues --label agent --reply-token GH_ISSUES_TOKEN --ack fix it`)
	if spec, _ := trigger.ReadSpec(w.triggerDir(), "loud"); !spec.Ack {
		t.Fatalf("spec lost --ack: %+v", spec)
	}
	fireTicket(t, w, "quiet", ghTicket)
	select {
	case <-done:
		t.Fatal("a trigger without --ack posted on fire")
	case <-time.After(100 * time.Millisecond):
	}
	fireTicket(t, w, "loud", ghTicket)
	waitReply(t, w, done)
	calls := f.got()
	if len(calls) != 1 || calls[0].rep.Kind != trigger.KindStart || calls[0].ref.Ref != "#12" || calls[0].token != syntheticGitHubWrite {
		t.Fatalf("calls = %+v", calls)
	}
	if show := triggerCmd(w, `trigger show loud`); !strings.Contains(show, "##trigger progress loud") {
		t.Errorf("show does not name the progress command:\n%s", show)
	}
}
