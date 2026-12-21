// SPDX-License-Identifier: Apache-2.0

package actors

// CHAT-TASK b step 2 RED (design out/chat-task-b-step2-design.md; security-lead
// 15681 a and c):
//   W1 the start plan: the pane group starts in the task's worktree with the
//      two chat task meta keys only; claude gets the prompt file, the worktree
//      as cwd and no ExtraArgs; a bad branch, meta key or agent writes nothing;
//   W2 the prompt file is 0600, made new (never an existing file), with a name
//      that is not the branch, and the launch line removes it once read;
//   A1 the durable audit stores ids only, in an append-only file stream, and
//      fails closed without JetStream;
//   A2 a start whose audit record cannot be stored does not start.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/worktree"
)

func chatTaskStartMsg() msg.MsgChatTaskStart {
	return msg.MsgChatTaskStart{
		Branch: "chat-fix-the-flaky-login-test-a1b2c3",
		Prompt: "[chat task from slack user U-OWNER]\nfix the flaky login test",
		Agent:  "claude",
		Meta:   map[string]string{"rysh.auto_approve": "false", "rysh.chat_task.from": "slack:U-OWNER"},
	}
}

func TestChatTaskStartMakesWorktreePane(t *testing.T) {
	root, tmp := t.TempDir(), t.TempDir()
	req := chatTaskStartMsg()
	p, err := planChatTaskStart(root, tmp, "lane-1", "p7", req)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	dir := worktree.Dir(root, req.Branch)
	if p.Dir != dir || p.Group.WorkingDir != dir || p.Group.LaneID != "lane-1" || p.Group.Title != req.Branch {
		t.Errorf("group %+v dir %q, want lane-1, title the branch, working dir %q", p.Group, p.Dir, dir)
	}
	var keys []string
	for k := range p.Group.Meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "rysh.auto_approve,rysh.chat_task.from" || p.Group.Meta["rysh.auto_approve"] != "false" {
		t.Errorf("meta %v, want exactly rysh.auto_approve=false and rysh.chat_task.from", p.Group.Meta)
	}
	l := p.Launch
	if l.Alias != "p7" || l.Cwd != dir || l.ExtraArgs != "" || l.PromptFile == "" || l.PromptFile != p.PromptFile || !l.PromptOnce {
		t.Errorf("launch %+v, want alias p7, cwd the worktree, no ExtraArgs, the prompt file read once", l)
	}

	// W2: the prompt file.
	if filepath.Dir(p.PromptFile) != tmp || strings.Contains(filepath.Base(p.PromptFile), "flaky") {
		t.Errorf("prompt file %q, want a random name in %s", p.PromptFile, tmp)
	}
	if st, err := os.Stat(p.PromptFile); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("prompt file: %v %v, want mode 0600", st, err)
	}
	if b, _ := os.ReadFile(p.PromptFile); string(b) != req.Prompt {
		t.Errorf("prompt file holds %q, want %q", b, req.Prompt)
	}
	if p2, _ := planChatTaskStart(root, tmp, "lane-1", "p8", req); p2.PromptFile == "" || p2.PromptFile == p.PromptFile {
		t.Errorf("a second start reused the prompt file name %q", p2.PromptFile)
	}
	line := claudeLaunchLine(claudePaneLaunch{SessionID: goodSID, PromptFile: "/t/p.md", PromptOnce: true})
	if !strings.Contains(line, `"$(cat /t/p.md; rm -f -- /t/p.md)"`) {
		t.Errorf("launch line does not remove the prompt file once read:\n  %s", line)
	}
	if line := claudeLaunchLine(claudePaneLaunch{SessionID: goodSID, PromptFile: "/t/p.md"}); strings.Contains(line, "rm -f") {
		t.Errorf("a plain prompt file is removed too:\n  %s", line)
	}

	// Bad requests make nothing.
	for name, bad := range map[string]func(*msg.MsgChatTaskStart){
		"branch shape":   func(m *msg.MsgChatTaskStart) { m.Branch = "chat-x-abcdef; rm -rf ~" },
		"branch outside": func(m *msg.MsgChatTaskStart) { m.Branch = "main" },
		"extra meta":     func(m *msg.MsgChatTaskStart) { m.Meta["rysh.auto_approve"] = "true" },
		"other key":      func(m *msg.MsgChatTaskStart) { m.Meta["rysh.policy"] = "off" },
		"agent":          func(m *msg.MsgChatTaskStart) { m.Agent = "codex" },
	} {
		r := chatTaskStartMsg()
		bad(&r)
		before, _ := os.ReadDir(tmp)
		if _, err := planChatTaskStart(root, tmp, "lane-1", "p9", r); err == nil {
			t.Errorf("%s: planned, want refused", name)
		}
		if after, _ := os.ReadDir(tmp); len(after) != len(before) {
			t.Errorf("%s: a refused start wrote a prompt file", name)
		}
	}
}

func sampleChatTaskAudit() msg.MsgChatTaskAudit {
	return msg.MsgChatTaskAudit{Humanoid: "assistant", Event: "start", Platform: "slack", Workspace: "T-HOME",
		Team: "T-HOME", User: "U-OWNER", PaneID: "pane-1", Time: time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)}
}

func TestChatTaskAuditRecordIsIDsOnly(t *testing.T) {
	nc, _ := startJetStreamNATS(t, filepath.Join(t.TempDir(), "js"))
	log := newChatTaskAuditLog(nc, "sess-1")
	if err := log.Append(sampleChatTaskAudit()); err != nil {
		t.Fatal(err)
	}
	recs, err := log.Records(10)
	if err != nil || len(recs) != 1 || recs[0].User != "U-OWNER" || recs[0].PaneID != "pane-1" {
		t.Fatalf("records %+v %v, want the one start", recs, err)
	}
	js, _ := nc.JetStream()
	m, err := js.GetMsg(chatTaskAuditStream("sess-1"), 1)
	if err != nil {
		t.Fatal(err)
	}
	var env msg.NATSEnvelope
	if err := json.Unmarshal(m.Data, &env); err != nil || env.TypeTag != msg.TagChatTaskAudit {
		t.Fatalf("not an envelope of %s: %v %q", msg.TagChatTaskAudit, err, env.TypeTag)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(env.Payload, &keys); err != nil {
		t.Fatal(err)
	}
	var got []string
	for k := range keys {
		got = append(got, k)
	}
	sort.Strings(got)
	if want := "event,humanoid,nonce,pane_id,platform,team,time,user,why,workspace"; strings.Join(got, ",") != want {
		t.Fatalf("stored keys %v, want exactly %s", got, want)
	}
	if info, err := js.StreamInfo(chatTaskAuditStream("sess-1")); err != nil ||
		!info.Config.DenyDelete || !info.Config.DenyPurge || info.Config.Storage != nats.FileStorage {
		t.Fatalf("stream is not file-backed append-only: %+v %v", info, err)
	}
	if err := newChatTaskAuditLog(startInProcessNATS(t), "sess-1").Append(sampleChatTaskAudit()); err == nil {
		t.Error("append without JetStream reported success")
	}
}

type failingChatTaskAudit struct{ n int }

func (f *failingChatTaskAudit) Append(msg.MsgChatTaskAudit) error {
	f.n++
	return errors.New("audit stream down")
}

type recordingChatTaskAudit struct{ recs []msg.MsgChatTaskAudit }

func (r *recordingChatTaskAudit) Append(rec msg.MsgChatTaskAudit) error {
	r.recs = append(r.recs, rec)
	return nil
}

func TestChatTaskStartStopsWhenAuditFails(t *testing.T) {
	h, adapter, fl, _ := chatTaskHumanoid(t)
	fa := &failingChatTaskAudit{}
	h.chatTaskAuditLog = fa
	before := len(adapter.sent)
	h.handleInboundMessage(slackMention(ctOwner, "task fix the flaky login test"))
	if n := len(fl.started()); n != 0 {
		t.Fatalf("launches = %d with the audit down, want 0", n)
	}
	if fa.n == 0 {
		t.Error("the start was not offered to the audit")
	}
	if got := adapter.sent[before:]; len(got) != 1 || !strings.Contains(got[0].Content, "not started") {
		t.Errorf("replies %+v, want one not started", got)
	}

	// With the audit up, the start is recorded with ids only.
	h, _, fl, _ = chatTaskHumanoid(t)
	ra := &recordingChatTaskAudit{}
	h.chatTaskAuditLog = ra
	h.handleInboundMessage(slackMention(ctOwner, "task fix the flaky login test"))
	if len(fl.started()) != 1 || len(ra.recs) == 0 {
		t.Fatalf("launches %d, records %d, want 1 and at least 1", len(fl.started()), len(ra.recs))
	}
	last := ra.recs[len(ra.recs)-1]
	if last.Event != "start" || last.User != ctOwner || last.Workspace != "T-HOME" || last.PaneID == "" {
		t.Errorf("record %+v, want the start with user, workspace and pane", last)
	}
	// The pane id is the launcher's own value: the fake launcher builds it
	// from the branch, which is a slug of the task text, so it is compared to
	// the launcher's id instead; a real pane id is a uuid. Every other field
	// must be free of the text.
	if want := "pane-" + fl.started()[0].Branch; last.PaneID != want {
		t.Errorf("record pane %q, want the launcher's pane %q", last.PaneID, want)
	}
	recs := append([]msg.MsgChatTaskAudit(nil), ra.recs...)
	for i := range recs {
		recs[i].PaneID = ""
	}
	b, _ := json.Marshal(recs)
	if strings.Contains(string(b), "flaky") {
		t.Errorf("audit records carry the task text: %s", b)
	}
}
