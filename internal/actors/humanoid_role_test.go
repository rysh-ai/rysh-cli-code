// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/agentic"
	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/channels/fakeplatform"
	"github.com/rysh-ai/rysh-cli-code/internal/memory"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

const roleSkill = `---
name: ops
description: Operations for Acme Test Ltd
role:
  handoff: [marketing]
contacts:
  slack:
    enabled: true
    bot_token: ${SLACK_BOT_TOKEN}
    app_token: ${SLACK_APP_TOKEN}
    governance: %s
---
You run operations for Acme Test Ltd.
`

func writeRoleSkill(t *testing.T, governance string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ops")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "SKILL.md")
	body := strings.Replace(roleSkill, "%s", governance, 1)
	if governance == "" {
		body = strings.Replace(body, "    governance: \n", "", 1)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHumanoidSkillFileRoleBlock(t *testing.T) {
	expand := func(s string) string { return s }
	for _, gov := range []string{"human", ""} {
		def, err := parseHumanoidFile(writeRoleSkill(t, gov), expand)
		if err != nil {
			t.Fatalf("governance %q: %v", gov, err)
		}
		if def.Role == nil || len(def.Role.Handoff) != 1 || def.Role.Handoff[0] != "marketing" {
			t.Fatalf("governance %q: role = %+v", gov, def.Role)
		}
	}
	if _, err := parseHumanoidFile(writeRoleSkill(t, "ai"), expand); err == nil || !strings.Contains(err.Error(), "role") {
		t.Fatalf("a role with slack governance ai was accepted (err %v)", err)
	}
}

func TestHumanoidRoleTravelsThroughSpawnAndKV(t *testing.T) {
	r := &msg.HumanoidRole{Handoff: []string{"marketing"}}
	create := msg.MsgHumanoidCreate{Name: "ops", Role: r}
	raw, _ := json.Marshal(create)
	var back msg.MsgHumanoidCreate
	if err := json.Unmarshal(raw, &back); err != nil || back.Role == nil || back.Role.Handoff[0] != "marketing" {
		t.Fatalf("MsgHumanoidCreate round trip lost the role: %s", raw)
	}
	if o := (humanoidKV{Role: r}).opts(); o.role != r {
		t.Error("the KV record does not restore the role")
	}
	h := &HumanoidActor{}
	humanoidOpts{role: r}.applyTo(h)
	if h.role != r {
		t.Error("applyTo does not set the role")
	}
	if e := newHumanoidEntry("ops", "", nil, humanoidOpts{role: r}, nil); e.role != r {
		t.Error("the registry entry drops the role")
	}
}

// roleE2E is an ops role humanoid for the test company "Acme Test Ltd" on a
// fake Slack, with in-process NATS and the role switched on.
type roleE2E struct {
	h        *HumanoidActor
	fake     *fakeplatform.Slack
	inbox    *nats.Subscription
	handoffs []*msg.MsgHumanoidPrompt
}

const (
	roleOwner    = "UOWNER0001"
	roleStranger = "USTRANGR99"
	roleOwner2   = "UOWNER0002" // a second approver
	roleChannel  = "CGENERAL01"
)

func newRoleE2E(t *testing.T) *roleE2E {
	t.Helper()
	t.Chdir(t.TempDir())
	const bot, app = "xoxb-synthetic-role-bot", "xapp-synthetic-role-app"
	fake := fakeplatform.NewSlack(bot, app)
	t.Cleanup(fake.Close)
	nc := startInProcessNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	cc := msg.ChannelConfig{Enabled: true, BotToken: bot, AppToken: app, APIBase: fake.URL(),
		ReplyMode: "mentions", Governance: "human", PairingPolicy: "request", Allowlist: []string{roleOwner, roleOwner2}}
	e := &roleE2E{fake: fake}
	h := &HumanoidActor{
		name: "ops", profile: "assistant", active: true, pub: pub, nc: nc,
		systemPrompt:       "You run operations for Acme Test Ltd.",
		llmPromptExecInbox: msg.T("pane", "ops", "llm_prompt_execution", "inbox"),
		conversations:      make(map[string]*ConversationContext),
		contacts:           map[string]msg.ChannelConfig{"slack": cc},
		governance:         map[string]string{"slack": "human"},
		adapters:           map[string]channels.ChannelAdapter{},
		adapterCtxs:        map[string]context.CancelFunc{},
		pairing:            channels.NewPairingStore(nil),
		role:               &msg.HumanoidRole{Handoff: []string{"marketing"}},
	}
	h.cfg.RyshDir = filepath.Join(t.TempDir(), ".rysh")
	h.mergeDeclaredAllowlists()
	// The mailbox: role messages are handled in line, as Receive would.
	h.roleSelf = func(m any) { h.handleRoleMsg(m) }
	h.handoffSend = func(m *msg.MsgHumanoidPrompt) error { e.handoffs = append(e.handoffs, m); return nil }
	inbox, err := nc.SubscribeSync(msg.T("humanoid", "ops", "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	e.inbox = inbox
	h.startChannel("slack", cc)
	if _, ok := h.adapters["slack"]; !ok {
		t.Fatal("slack adapter did not start against the fake")
	}
	t.Cleanup(func() { h.stopChannel("slack") })
	if err := h.startRole(); err != nil {
		t.Fatalf("startRole: %v", err)
	}
	e.h = h
	return e
}

// deliver hands the next inbound to the humanoid, as the mailbox would.
func (e *roleE2E) deliver(t *testing.T) {
	t.Helper()
	m, err := e.inbox.NextMsg(5 * time.Second)
	if err != nil {
		t.Fatalf("no inbound reached the humanoid: %v", err)
	}
	var env natsEnvelope
	if err := json.Unmarshal(m.Data, &env); err != nil {
		t.Fatal(err)
	}
	var in msg.MsgHumanoidInboundMessage
	if err := json.Unmarshal(env.Payload, &in); err != nil {
		t.Fatal(err)
	}
	e.h.handleInboundMessage(&in)
}

func (e *roleE2E) posts(channel string) []fakeplatform.SlackSend {
	var out []fakeplatform.SlackSend
	for _, s := range e.fake.Sends() {
		if s.Channel == channel {
			out = append(out, s)
		}
	}
	return out
}

func TestRoleAgentOpsOnTestCompanyEndToEnd(t *testing.T) {
	e := newRoleE2E(t)
	h := e.h
	ownerDM := e.fake.DMChannel(roleOwner)

	// 1. Memory: ops remembers a fact; a restart (new handle) puts it in the prompt.
	if _, err := h.roleMemory.Add(memory.KindFact, "Acme Test Ltd invoices go out on the 1st.", "ops", nil); err != nil {
		t.Fatal(err)
	}
	again, err := memory.OpenRole(h.cfg.RyshDir, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if p := agentic.AppendRoleMemory(h.systemPrompt, again, nil); !strings.Contains(p, "invoices go out on the 1st") {
		t.Fatalf("restarted role prompt lacks its memory: %q", p)
	}
	var ct agentic.HumanoidChannelTools
	h.applyRoleTools(&ct)
	if ct.RoleMemory == nil || ct.Handoff == nil {
		t.Fatalf("role tools not wired: memory %v handoff %v", ct.RoleMemory != nil, ct.Handoff != nil)
	}

	// 2. Hand-off to marketing goes through the registry; finance is refused.
	if err := h.roleHandoff("marketing", "Write the launch post for Acme Test Ltd"); err != nil {
		t.Fatal(err)
	}
	if len(e.handoffs) != 1 || e.handoffs[0].HumanoidName != "marketing" ||
		e.handoffs[0].Prompt != "[hand-off from ops] Write the launch post for Acme Test Ltd" {
		t.Fatalf("hand-offs = %+v", e.handoffs)
	}
	raw, _ := json.Marshal(map[string]string{"role": "finance", "task": "pay"})
	if out, _ := ct.Handoff.Execute(context.Background(), raw); out.Error == "" {
		t.Error("a hand-off to a role not on the list was sent")
	}

	// 3. A Slack post needs the owner's yes in Slack.
	id := h.drafts.Create("slack", roleChannel, "", "Acme Test Ltd launch: today 10:00 UTC", "")
	if got := e.posts(roleChannel); len(got) != 0 {
		t.Fatalf("posted before approval: %+v", got)
	}
	notices := e.posts(ownerDM)
	if len(notices) != 1 || !strings.Contains(notices[0].Text, "[approval required]") ||
		!strings.Contains(notices[0].Text, "Acme Test Ltd launch") || !strings.Contains(notices[0].Text, id) {
		t.Fatalf("approval notice = %+v", notices)
	}
	noticeTS := notices[0].TS

	// The model cannot send it itself.
	if d, _ := h.drafts.Get(id); d.Approved() {
		t.Fatal("the draft is approved before anyone answered")
	}

	// A stranger's yes and the owner's yes outside the thread do nothing.
	e.fake.PushDM(roleStranger, "yes")
	e.deliver(t)
	e.fake.PushDM(roleOwner, "yes")
	e.deliver(t)
	// The other approver cannot answer the owner's DM (only its own).
	e.fake.PushDMReplyIn(roleOwner2, noticeTS, "yes")
	e.deliver(t)
	// Free text in the thread does nothing either.
	e.fake.PushDMReplyIn(roleOwner, noticeTS, "looks fine I guess")
	e.deliver(t)
	if got := e.posts(roleChannel); len(got) != 0 {
		t.Fatalf("posted without the owner's yes in the thread: %+v", got)
	}
	// Nor does a "send" typed to the role's LLM (pane, @ops or a hand-off):
	// the old pane approval path is closed for a role.
	if p := h.buildSlackGovernedPrompt("send"); strings.Contains(p, "call slack_send with draft_id") {
		t.Errorf("a pane send approved a role draft: %q", p)
	}
	if d, _ := h.drafts.Get(id); d.Approved() {
		t.Fatal("the draft was approved outside the approval thread")
	}

	// The owner's yes in the thread posts exactly the draft, once.
	e.fake.PushDMReplyIn(roleOwner, noticeTS, "yes")
	e.deliver(t)
	got := e.posts(roleChannel)
	if len(got) != 1 || got[0].Text != "Acme Test Ltd launch: today 10:00 UTC" {
		t.Fatalf("channel posts after yes = %+v", got)
	}
	if _, ok := h.drafts.Get(id); ok {
		t.Error("the sent draft is still in the store")
	}
	e.fake.PushDMReplyIn(roleOwner, noticeTS, "yes")
	e.deliver(t)
	if n := len(e.posts(roleChannel)); n != 1 {
		t.Errorf("a second yes posted again (%d posts)", n)
	}

	// 4. No discards the draft.
	id2 := h.drafts.Create("slack", roleChannel, "", "Second draft", "")
	var ts2 string
	for _, s := range e.posts(ownerDM) {
		if strings.Contains(s.Text, id2) {
			ts2 = s.TS
		}
	}
	if ts2 == "" {
		t.Fatal("no approval notice for the second draft")
	}
	e.fake.PushDMReplyIn(roleOwner, ts2, "no")
	e.deliver(t)
	if _, ok := h.drafts.Get(id2); ok {
		t.Error("a rejected draft is still in the store")
	}
	if n := len(e.posts(roleChannel)); n != 1 {
		t.Errorf("a rejected draft was posted (%d posts)", n)
	}
}

func TestRoleAgentWithoutApproverCannotSend(t *testing.T) {
	e := newRoleE2E(t)
	cc := e.h.contacts["slack"]
	cc.Allowlist = nil
	e.h.contacts["slack"] = cc
	e.h.drafts.Create("slack", roleChannel, "", "No one can approve this", "")
	for _, s := range e.fake.Sends() {
		if s.Channel == roleChannel || strings.Contains(s.Text, "No one can approve this") {
			t.Fatalf("a draft with no approver reached Slack: %+v", s)
		}
	}
}

func TestRoleAgentSlackAlwaysHumanGoverned(t *testing.T) {
	h := &HumanoidActor{slackGovernance: "ai", role: &msg.HumanoidRole{}}
	if !h.slackHumanGoverned() {
		t.Error("a role agent's slack_send is not human-governed under governance ai")
	}
	if (&HumanoidActor{slackGovernance: "ai"}).slackHumanGoverned() {
		t.Error("a plain humanoid under governance ai became human-governed")
	}
}
