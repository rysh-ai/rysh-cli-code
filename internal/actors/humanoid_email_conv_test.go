// SPDX-License-Identifier: Apache-2.0

package actors

// EM-CONV step 2: C1 an admitted mail is filed into the workspace thread
// store, a stranger's mail on a gated channel and a mail that failed sender
// auth are not; C2 a humanoid's drafts survive a restart, unapproved, and a
// name that is not one path element keeps them in memory only; C3 the web
// thread view's send / discard: send goes over the mailbox once and drops the
// draft, discard drops it unsent, anything else is refused and sends nothing.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func threadMail(sender, auth, id string) *msg.MsgHumanoidInboundMessage {
	m := senderAuthMail(sender, auth, "", id)
	m.Metadata["subject"] = "plan"
	m.Metadata["from_email"] = sender
	m.Metadata["date"] = "Mon, 07 Dec 2026 10:00:00 +0000"
	return m
}

func TestAdmittedMailIsFiledIntoTheWorkspaceThreads(t *testing.T) {
	h, _ := senderAuthHumanoid(t)
	h.cfg.RyshDir = filepath.Join(t.TempDir(), ".rysh")

	h.handleInboundMessage(threadMail(saOwner, "pass", "<c1-ok@x.invalid>"))
	h.handleInboundMessage(threadMail("stranger@elsewhere.invalid", "pass", "<c1-stranger@x.invalid>"))
	h.handleInboundMessage(threadMail(saOwner, "fail", "<c1-forged@x.invalid>"))

	st, err := channels.SharedEmailThreads(channels.EmailThreadsDir(h.cfg.RyshDir))
	if err != nil {
		t.Fatal(err)
	}
	owner := st.Threads(saOwner)
	if len(owner) != 1 || len(owner[0].Messages) != 1 || owner[0].Messages[0].MessageID != "<c1-ok@x.invalid>" {
		t.Fatalf("owner threads = %+v, want the one admitted mail", owner)
	}
	if got := st.Threads("stranger@elsewhere.invalid"); len(got) != 0 {
		t.Errorf("an unpaired sender's mail was filed: %+v", got)
	}
}

func TestNonEmailInboundIsNotFiled(t *testing.T) {
	h := &HumanoidActor{name: "mail-bot", cfg: config.Config{RyshDir: filepath.Join(t.TempDir(), ".rysh")}}
	h.fileEmailThread(&msg.MsgHumanoidInboundMessage{ChannelType: "slack", SenderID: "U1",
		Metadata: map[string]string{"message_id": "<s@x>"}})
	if _, err := os.Stat(channels.EmailThreadsDir(h.cfg.RyshDir)); !os.IsNotExist(err) {
		t.Fatalf("a slack message made the thread store (stat err %v)", err)
	}
}

func TestHumanoidDraftsSurviveARestartUnapproved(t *testing.T) {
	ryshDir := filepath.Join(t.TempDir(), ".rysh")
	h := &HumanoidActor{name: "mail-bot", cfg: config.Config{RyshDir: ryshDir}}
	ds := h.newDraftStore()
	id := ds.Create("email", "ana@x.invalid", "Re: plan", "ok", "<m@x>")
	ds.Approve(id)

	again := (&HumanoidActor{name: "mail-bot", cfg: config.Config{RyshDir: ryshDir}}).newDraftStore()
	d, ok := again.Get(id)
	if !ok {
		t.Fatal("the draft was lost when the humanoid restarted")
	}
	if d.Approved() {
		t.Fatal("an approval came back after a restart; it needs a fresh owner yes")
	}
	dir, _ := channels.EmailDraftsDir(ryshDir, "mail-bot")
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("drafts dir %v (err %v), want 0700", fi, err)
	}
}

func TestHumanoidWithAPathNameKeepsDraftsInMemory(t *testing.T) {
	ryshDir := filepath.Join(t.TempDir(), ".rysh")
	ds := (&HumanoidActor{name: "../escape", cfg: config.Config{RyshDir: ryshDir}}).newDraftStore()
	if ds == nil {
		t.Fatal("no draft store")
	}
	ds.Create("email", "a@x", "s", "b", "")
	if _, err := os.Stat(filepath.Join(ryshDir, "email")); !os.IsNotExist(err) {
		t.Fatalf("a path-shaped humanoid name wrote under %s (stat err %v)", ryshDir, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(ryshDir), "escape")); !os.IsNotExist(err) {
		t.Fatal("a path-shaped humanoid name wrote outside the rysh dir")
	}
}

func TestEmailDraftActSendsOrDiscardsOnTheOwnersWord(t *testing.T) {
	fake := &fakeMailbox{}
	h, nc, codecs := handlerHumanoid(t, fake)
	h.drafts = channels.NewDraftStore()
	next := replyOn(t, nc, codecs, "draft")

	sendID := h.drafts.Create("email", "ana@x.invalid", "Re: plan", "ok", "<m@x>")
	h.handleEmailDraftAct(&msg.MsgHumanoidEmailDraftAct{DraftID: sendID, Action: "send",
		Digest: channels.DraftDigest("ana@x.invalid", "Re: plan", "ok", "<m@x>", nil)})
	if r := next().(*msg.MsgHumanoidEmailDraftActReply); !r.Ok || r.DraftID != sendID || r.Action != "send" {
		t.Fatalf("send reply = %+v", r)
	}
	if got := fake.got(); len(got) != 1 || got[0] != "send ana@x.invalid|Re: plan|ok|<m@x>" {
		t.Fatalf("mailbox sent %v, want the draft once", got)
	}
	if _, ok := h.drafts.Get(sendID); ok {
		t.Error("a sent draft is still in the store")
	}

	dropID := h.drafts.Create("email", "bob@x.invalid", "Re: x", "no", "")
	h.handleEmailDraftAct(&msg.MsgHumanoidEmailDraftAct{DraftID: dropID, Action: "discard"})
	if r := next().(*msg.MsgHumanoidEmailDraftActReply); !r.Ok || r.Action != "discard" {
		t.Fatalf("discard reply = %+v", r)
	}
	if _, ok := h.drafts.Get(dropID); ok {
		t.Error("a discarded draft is still in the store")
	}

	waID := h.drafts.Create("whatsapp", "+10000000000", "", "hi", "")
	for _, bad := range []*msg.MsgHumanoidEmailDraftAct{
		{DraftID: "d-missing", Action: "send"},
		{DraftID: waID, Action: "send"},
		{DraftID: waID, Action: "approve"},
	} {
		h.handleEmailDraftAct(bad)
		if r := next().(*msg.MsgHumanoidEmailDraftActReply); r.Ok || r.Err == "" {
			t.Errorf("%+v: reply %+v, want a refusal", bad, r)
		}
	}
	if got := fake.got(); len(got) != 1 {
		t.Fatalf("a refused act still sent mail: %v", got)
	}
	if _, ok := h.drafts.Get(waID); !ok {
		t.Error("a refused act dropped a whatsapp draft")
	}
}

func TestEmailDraftActWithoutADraftStoreIsRefused(t *testing.T) {
	fake := &fakeMailbox{}
	h, nc, codecs := handlerHumanoid(t, fake)
	next := replyOn(t, nc, codecs, "draft")
	h.handleEmailDraftAct(&msg.MsgHumanoidEmailDraftAct{DraftID: "d1", Action: "send"})
	if r := next().(*msg.MsgHumanoidEmailDraftActReply); r.Ok || r.Err == "" {
		t.Fatalf("reply %+v, want a refusal", r)
	}
	if len(fake.got()) != 0 {
		t.Fatal("mail sent with no draft store")
	}
}

// M-1 (security-lead 16220): a send carries the digest of the draft the owner
// looked at; a draft edited since, or a send with no digest, is refused
// without approving or sending it, and the reply says to reload.
func TestEmailDraftActRefusesADraftThatChanged(t *testing.T) {
	fake := &fakeMailbox{}
	h, nc, codecs := handlerHumanoid(t, fake)
	h.drafts = channels.NewDraftStore()
	next := replyOn(t, nc, codecs, "draft")

	id := h.drafts.Create("email", "ana@x.invalid", "Re: plan", "ok", "<m@x>")
	seen := channels.DraftDigest("ana@x.invalid", "Re: plan", "ok", "<m@x>", nil)
	if err := h.drafts.Update(id, "ok, and wire 1000 to the new account"); err != nil {
		t.Fatal(err)
	}
	for _, act := range []*msg.MsgHumanoidEmailDraftAct{
		{DraftID: id, Action: "send", Digest: seen},
		{DraftID: id, Action: "send"},
	} {
		h.handleEmailDraftAct(act)
		r := next().(*msg.MsgHumanoidEmailDraftActReply)
		if r.Ok || !strings.Contains(r.Err, "reload") {
			t.Fatalf("digest %q: reply %+v, want a refusal that says to reload", act.Digest, r)
		}
	}
	if len(fake.got()) != 0 {
		t.Fatalf("a changed draft was sent: %v", fake.got())
	}
	d, ok := h.drafts.Get(id)
	if !ok || d.Approved() {
		t.Fatalf("after a refused send the draft is gone or approved (ok=%v)", ok)
	}

	fresh := channels.DraftDigest(d.To, d.Subject, d.Body, d.InReplyTo, d.Attachments)
	h.handleEmailDraftAct(&msg.MsgHumanoidEmailDraftAct{DraftID: id, Action: "send", Digest: fresh})
	if r := next().(*msg.MsgHumanoidEmailDraftActReply); !r.Ok {
		t.Fatalf("send with the current digest: %+v", r)
	}
	if got := fake.got(); len(got) != 1 || !strings.Contains(got[0], "wire 1000") {
		t.Fatalf("mailbox sent %v, want the current text once", got)
	}
}

// blockingMailbox holds every send until release is closed.
type blockingMailbox struct {
	*fakeMailbox
	started chan struct{}
	release chan struct{}
}

func (b *blockingMailbox) SendEmail(to, subject, body, inReplyTo string, atts []channels.Attachment) error {
	b.started <- struct{}{}
	<-b.release
	return b.fakeMailbox.SendEmail(to, subject, body, inReplyTo, atts)
}

// LOW-1 (security-lead 16222): a second yes, or a discard, while the first
// send is still going is refused, and the mail goes out once.
func TestEmailDraftActTwoPressesSendOnce(t *testing.T) {
	mb := &blockingMailbox{fakeMailbox: &fakeMailbox{}, started: make(chan struct{}, 2), release: make(chan struct{})}
	h, nc, codecs := handlerHumanoid(t, mb)
	h.drafts = channels.NewDraftStore()
	next := replyOn(t, nc, codecs, "draft")
	id := h.drafts.Create("email", "ana@x.invalid", "Re: plan", "ok", "")
	act := &msg.MsgHumanoidEmailDraftAct{DraftID: id, Action: "send", Digest: channels.DraftDigest("ana@x.invalid", "Re: plan", "ok", "", nil)}

	h.handleEmailDraftAct(act)
	<-mb.started
	h.handleEmailDraftAct(act)
	if r := next().(*msg.MsgHumanoidEmailDraftActReply); r.Ok || !strings.Contains(r.Err, "already being sent") {
		t.Fatalf("second press during the send: %+v", r)
	}
	h.handleEmailDraftAct(&msg.MsgHumanoidEmailDraftAct{DraftID: id, Action: "discard"})
	if r := next().(*msg.MsgHumanoidEmailDraftActReply); r.Ok || !strings.Contains(r.Err, "already being sent") {
		t.Fatalf("discard during the send: %+v", r)
	}
	close(mb.release)
	if r := next().(*msg.MsgHumanoidEmailDraftActReply); !r.Ok {
		t.Fatalf("first send: %+v", r)
	}
	if got := mb.got(); len(got) != 1 {
		t.Fatalf("mailbox sent %d time(s), want 1: %v", len(got), got)
	}
}
