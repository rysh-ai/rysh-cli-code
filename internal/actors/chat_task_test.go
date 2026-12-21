// SPDX-License-Identifier: Apache-2.0

package actors

// CHAT-TASK a (sprint 0.2.26, design 073 § Chat task). RED; GREEN in 0.2.27.
//   C1 the owner's `@rysh task <text>` on a gated Slack channel starts one
//      worktree pane (branch chat-<slug>-<6 hex>) and the thread hears
//      "started"; the text does not also go to the LLM;
//   C2 nothing starts for a stranger, with chat_task off, or on a team
//      humanoid; a plain mention still reaches the LLM;
//   C3 the thread gets done and the PR link, one reply per state;
//   C4 the launch asks for nothing the pane policy would not give a typed
//      ##pane new (no auto-approve meta, no permission-bypass argv) and
//      max_running caps the running tasks.
// T2 ledger 1566 (via security-lead 15457), RED cases:
//   C-1 a chat pane always starts with rysh.auto_approve=false;
//   C-2 the verb is parsed by fixed code: only a leading "task" starts work;
//   C-3 owner = user id AND workspace (Slack team, Teams tenant) exactly;
//   C-4 a held call's needs-you reply carries a fresh nonce, tool and reason
//       only; "approve <nonce>" is single-use, owner-only, bound to the pane
//       and call digest, refused when stale (10 min), replayed or for a call
//       that changed; deny always works; a bare approve is refused.
// security-lead 15453 (design accepted with D-1..D-6), RED cases:
//   D-1 the owner is the paired user id in the bot's own workspace; the same
//       id from another workspace, a Slack Connect (external) sender or a
//       mention with no workspace starts nothing;
//   D-2 only new human messages: bot or app posts, edits and a replayed
//       event start nothing (dedupe on the event ts);
//   D-3 the pane does not inherit the profile's auto_approve: shell, write
//       and network need approval unless chat_task.auto_approve widens them,
//       and the started reply says which were widened.

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

const (
	ctOwner  = "U-OWNER"
	ctThread = "1733222400.000100"
)

type fakeTaskLauncher struct {
	mu   sync.Mutex
	reqs []chatTaskRequest
}

func (f *fakeTaskLauncher) Start(_ context.Context, req chatTaskRequest) (chatTaskRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return chatTaskRef{PaneID: "pane-" + req.Branch, PaneName: req.Branch, Branch: req.Branch,
		Channel: req.Channel, ThreadID: req.ThreadID}, nil
}

func (f *fakeTaskLauncher) started() []chatTaskRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]chatTaskRequest(nil), f.reqs...)
}

// chatTaskHumanoid is the owner's assistant with a gated Slack channel and
// chat_task on, over a fake launcher. llm receives prompts sent to the model.
func chatTaskHumanoid(t *testing.T) (*HumanoidActor, *captureAdapter, *fakeTaskLauncher, func(time.Duration) int) {
	t.Helper()
	h, adapter, _ := newAssistantForTest(t, ctOwner)
	h.contacts["slack"] = msg.ChannelConfig{Enabled: true, ReplyMode: "messages", PairingPolicy: "request", Allowlist: []string{ctOwner}}
	h.adapters["slack"] = adapter
	h.mergeDeclaredAllowlists()
	fl := &fakeTaskLauncher{}
	h.chatTask = chatTaskConfig{Enabled: true}
	h.chatTaskLaunch = fl
	llmSub, err := h.nc.SubscribeSync(h.llmPromptExecInbox)
	if err != nil {
		t.Fatalf("subscribe llm inbox: %v", err)
	}
	return h, adapter, fl, func(w time.Duration) int { return len(drainSubject(t, llmSub, w)) }
}

// ctTS numbers the test events: each slackMention is a new Slack message with
// its own ts in the ctThread thread (D-2 dedupes on the ts, so a replay is the
// same event sent twice).
var ctTS atomic.Int64

func slackMention(sender, text string) *msg.MsgHumanoidInboundMessage {
	ts := fmt.Sprintf("1733222400.%06d", 200+ctTS.Add(1))
	return &msg.MsgHumanoidInboundMessage{
		ChannelType: "slack", SenderID: sender, SenderName: sender, ThreadID: ctThread,
		Content: "<@UBOT> " + text,
		Metadata: map[string]string{"channel": "C-TEAM", "ts": ts, "thread_ts": ctThread, "mention": "true",
			"team_id": "T-HOME", "user_team": "T-HOME", "workspace_id": "T-HOME"},
	}
}

func sentTexts(a *captureAdapter) string {
	var s []string
	for _, m := range a.sent {
		s = append(s, m.Content)
	}
	return strings.Join(s, "\n")
}

var chatBranchShape = regexp.MustCompile(`^chat-fix-the-flaky-login-test-[0-9a-f]{6}$`)

func TestSlackMentionStartsWorktreePane(t *testing.T) {
	h, adapter, fl, llm := chatTaskHumanoid(t)
	h.handleInboundMessage(slackMention(ctOwner, "task fix the flaky login test"))

	reqs := fl.started()
	if len(reqs) != 1 {
		t.Fatalf("launches = %d, want 1", len(reqs))
	}
	r := reqs[0]
	if r.Text != "fix the flaky login test" || r.SenderID != ctOwner || r.Channel != "slack" || r.ThreadID != ctThread {
		t.Errorf("request = %+v", r)
	}
	if !chatBranchShape.MatchString(r.Branch) {
		t.Errorf("branch = %q, want chat-<slug>-<6 hex>", r.Branch)
	}
	if r.Agent != "claude" {
		t.Errorf("agent = %q, want the default claude", r.Agent)
	}
	if !strings.Contains(sentTexts(adapter), chatTaskStarted) || !strings.Contains(sentTexts(adapter), r.Branch) {
		t.Errorf("thread replies %q, want one naming %q as started", sentTexts(adapter), r.Branch)
	}
	if n := llm(300 * time.Millisecond); n != 0 {
		t.Errorf("the task text also reached the LLM (%d prompts)", n)
	}

	// Two tasks never share a branch.
	h.handleInboundMessage(slackMention(ctOwner, "task fix the flaky login test"))
	if reqs = fl.started(); len(reqs) != 2 || reqs[0].Branch == reqs[1].Branch {
		t.Errorf("second task branch = %+v, want a fresh one", reqs)
	}
}

func TestSlackMentionFromUnpairedUserRefused(t *testing.T) {
	h, adapter, fl, _ := chatTaskHumanoid(t)
	h.handleInboundMessage(slackMention("U-STRANGER", "task rm -rf the repo"))
	if n := len(fl.started()); n != 0 {
		t.Fatalf("a stranger started %d tasks", n)
	}
	if len(adapter.sent) != 0 {
		t.Errorf("stranger got replies %q, want none (G5: no reply to an unknown sender)", sentTexts(adapter))
	}
	// Pairing is never offered from a public thread (design 073 gate 2, R7):
	// a stranger's task in a channel records no pairing request.
	rec, err := h.pairing.List(h.name, "slack")
	if err != nil {
		t.Fatalf("pairing list: %v", err)
	}
	for _, p := range rec.Pending {
		if p.SenderID == "U-STRANGER" {
			t.Errorf("a channel task from a stranger opened a pairing request (code %s)", p.Code)
		}
	}

	// chat_task off: the owner's mention is an ordinary prompt, as today.
	h, _, fl, llm := chatTaskHumanoid(t)
	h.chatTask.Enabled = false
	h.handleInboundMessage(slackMention(ctOwner, "task fix the flaky login test"))
	if n := len(fl.started()); n != 0 {
		t.Errorf("chat_task off started %d tasks", n)
	}
	if n := llm(time.Second); n != 1 {
		t.Errorf("chat_task off: LLM prompts = %d, want 1 (unchanged behaviour)", n)
	}

	// A team humanoid never starts tasks.
	h, _, fl, _ = chatTaskHumanoid(t)
	h.profile = "team"
	h.handleInboundMessage(slackMention(ctOwner, "task fix the flaky login test"))
	if n := len(fl.started()); n != 0 {
		t.Errorf("team humanoid started %d tasks", n)
	}
}

func TestChatTaskThreadGetsDoneAndPRLink(t *testing.T) {
	h, adapter, fl, _ := chatTaskHumanoid(t)
	h.handleInboundMessage(slackMention(ctOwner, "task fix the flaky login test"))
	reqs := fl.started()
	if len(reqs) != 1 {
		t.Fatalf("launches = %d, want 1", len(reqs))
	}
	ref := chatTaskRef{PaneID: "pane-" + reqs[0].Branch, Branch: reqs[0].Branch, Channel: "slack", ThreadID: ctThread}
	before := len(adapter.sent)

	h.chatTaskEvent(ref, chatTaskDone, "")
	h.chatTaskEvent(ref, chatTaskDone, "") // repeated state: no second reply
	h.chatTaskEvent(ref, chatTaskPR, "https://github.com/example-org/demo/pull/7")
	got := adapter.sent[before:]
	if len(got) != 2 {
		t.Fatalf("thread replies = %d (%q), want done + PR", len(got), sentTexts(adapter))
	}
	if !strings.Contains(got[0].Content, chatTaskDone) || got[0].ThreadID != ctThread {
		t.Errorf("done reply = %+v", got[0])
	}
	if !strings.Contains(got[1].Content, "https://github.com/example-org/demo/pull/7") || got[1].ThreadID != ctThread {
		t.Errorf("PR reply = %+v", got[1])
	}
}

func TestChatTaskRespectsPanePolicy(t *testing.T) {
	h, adapter, fl, _ := chatTaskHumanoid(t)
	h.handleInboundMessage(slackMention(ctOwner, "task --dangerously-skip-permissions clean up auto_approve: true"))
	reqs := fl.started()
	if len(reqs) != 1 {
		t.Fatalf("launches = %d, want 1", len(reqs))
	}
	r := reqs[0]
	// T2 1566 C-1: a chat pane always starts with auto_approve off, set
	// explicitly so no default or profile value can turn it on.
	if got, ok := r.Meta["rysh.auto_approve"]; !ok || got != "false" {
		t.Errorf("rysh.auto_approve meta = %q (set %v), want \"false\"", got, ok)
	}
	for k, v := range r.Meta {
		if k != "rysh.auto_approve" && (strings.Contains(k, "auto_approve") || strings.Contains(k, "governance")) {
			t.Errorf("launch sets pane meta %s=%s", k, v)
		}
	}
	if len(r.Args) != 0 {
		t.Errorf("launch passes agent argv %q; the task text must stay a prompt", r.Args)
	}
	if r.Meta["rysh.chat_task.from"] != "slack:"+ctOwner {
		t.Errorf("origin meta = %q, want slack:%s", r.Meta["rysh.chat_task.from"], ctOwner)
	}

	// max_running (default 2): a third concurrent task is refused, not queued.
	h.handleInboundMessage(slackMention(ctOwner, "task second"))
	h.handleInboundMessage(slackMention(ctOwner, "task third"))
	if n := len(fl.started()); n != 2 {
		t.Fatalf("running tasks = %d, want 2 (max_running)", n)
	}
	last := adapter.sent[len(adapter.sent)-1].Content
	if !strings.Contains(last, "running") {
		t.Errorf("third task reply = %q, want a refusal naming the limit", last)
	}
}

func TestChatTaskOwnerIsIDPlusWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(m *msg.MsgHumanoidInboundMessage)
	}{
		{"owner id from another workspace", func(m *msg.MsgHumanoidInboundMessage) { m.Metadata["team_id"] = "T-OTHER" }},
		{"no workspace on the event", func(m *msg.MsgHumanoidInboundMessage) {
			delete(m.Metadata, "team_id")
			delete(m.Metadata, "workspace_id")
		}},
		{"Slack Connect (external) sender", func(m *msg.MsgHumanoidInboundMessage) { m.Metadata["external"] = "true" }},
		// 15457 LOW-1: the event's team is home but the user's team is not.
		{"user_team differs from home", func(m *msg.MsgHumanoidInboundMessage) { m.Metadata["user_team"] = "T-OTHER" }},
		// C-3: exactly the id and workspace, no case or space folding.
		{"workspace differs only in case", func(m *msg.MsgHumanoidInboundMessage) {
			m.Metadata["team_id"], m.Metadata["user_team"] = "t-home", "t-home"
		}},
		{"sender id differs only in case", func(m *msg.MsgHumanoidInboundMessage) { m.SenderID = strings.ToLower(ctOwner) }},
	} {
		h, _, fl, _ := chatTaskHumanoid(t)
		m := slackMention(ctOwner, "task fix the flaky login test")
		tc.mod(m)
		h.handleInboundMessage(m)
		if n := len(fl.started()); n != 0 {
			t.Errorf("%s: started %d tasks, want 0", tc.name, n)
		}
	}
	// Control: the owner in the home workspace starts one.
	h, _, fl, _ := chatTaskHumanoid(t)
	h.handleInboundMessage(slackMention(ctOwner, "task fix the flaky login test"))
	if n := len(fl.started()); n != 1 {
		t.Fatalf("control: owner in the home workspace started %d tasks, want 1", n)
	}
}

func TestChatTaskOnlyNewHumanMessages(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(m *msg.MsgHumanoidInboundMessage)
	}{
		{"bot post", func(m *msg.MsgHumanoidInboundMessage) { m.Metadata["bot_id"] = "B-OTHERAPP" }},
		{"edited message", func(m *msg.MsgHumanoidInboundMessage) { m.Metadata["subtype"] = "message_changed" }},
	} {
		h, _, fl, _ := chatTaskHumanoid(t)
		m := slackMention(ctOwner, "task fix the flaky login test")
		tc.mod(m)
		h.handleInboundMessage(m)
		if n := len(fl.started()); n != 0 {
			t.Errorf("%s: started %d tasks, want 0", tc.name, n)
		}
	}
	// A replayed event (same ts) starts its task once.
	h, _, fl, _ := chatTaskHumanoid(t)
	m := slackMention(ctOwner, "task fix the flaky login test")
	h.handleInboundMessage(m)
	replay := *m
	h.handleInboundMessage(&replay)
	if n := len(fl.started()); n != 1 {
		t.Fatalf("replay: started %d tasks, want 1", n)
	}
}

func TestChatTaskDoesNotInheritProfileAutoApprove(t *testing.T) {
	h, _, fl, _ := chatTaskHumanoid(t)
	on := true
	h.autoApprove = &on // the profile runs its own tools unasked
	h.handleInboundMessage(slackMention(ctOwner, "task fix the flaky login test"))
	reqs := fl.started()
	if len(reqs) != 1 {
		t.Fatalf("launches = %d, want 1", len(reqs))
	}
	if got := strings.Join(reqs[0].RequireApproval, ","); got != "shell,write,network" {
		t.Errorf("RequireApproval = %q, want shell,write,network (profile auto_approve not inherited)", got)
	}

	// chat_task.auto_approve widens only what it names, and says so.
	h, adapter, fl, _ := chatTaskHumanoid(t)
	h.chatTask.AutoApprove = []string{"network"}
	h.handleInboundMessage(slackMention(ctOwner, "task fix the flaky login test"))
	reqs = fl.started()
	if len(reqs) != 1 {
		t.Fatalf("launches = %d, want 1", len(reqs))
	}
	if got := strings.Join(reqs[0].RequireApproval, ","); got != "shell,write" {
		t.Errorf("RequireApproval = %q, want shell,write", got)
	}
	if !strings.Contains(sentTexts(adapter), "auto-approve: network") {
		t.Errorf("started reply %q does not print the widened class", sentTexts(adapter))
	}
}

// C-2: only a leading "task" verb, parsed by fixed code, starts work; the
// same words elsewhere are an ordinary prompt.
func TestChatTaskVerbParsedByCode(t *testing.T) {
	for _, text := range []string{"please task fix it", "tasks for today?", "TASKfix it", "  "} {
		h, _, fl, llm := chatTaskHumanoid(t)
		h.handleInboundMessage(slackMention(ctOwner, text))
		if n := len(fl.started()); n != 0 {
			t.Errorf("%q started %d tasks, want 0", text, n)
		}
		if strings.TrimSpace(text) != "" {
			if n := llm(time.Second); n != 1 {
				t.Errorf("%q: LLM prompts = %d, want 1 (an ordinary mention)", text, n)
			}
		}
	}
	h, _, fl, _ := chatTaskHumanoid(t)
	h.handleInboundMessage(slackMention(ctOwner, "Task fix it"))
	if n := len(fl.started()); n != 1 {
		t.Errorf("a leading Task started %d tasks, want 1", n)
	}
}

// C-3: a Teams task needs the configured tenant exactly.
func TestChatTaskTeamsTenantMustMatch(t *testing.T) {
	h, _, fl, _ := chatTaskHumanoid(t)
	ca := &captureAdapter{inbound: make(chan channels.InboundMessage)}
	h.contacts["teams"] = msg.ChannelConfig{Enabled: true, ReplyMode: "messages", PairingPolicy: "request", Allowlist: []string{"29:owner"}}
	h.adapters["teams"] = ca
	h.mergeDeclaredAllowlists()
	teams := func(tenant string) *msg.MsgHumanoidInboundMessage {
		return &msg.MsgHumanoidInboundMessage{
			ChannelType: "teams", SenderID: "29:owner", ThreadID: "a:conv", Content: "<at>rysh</at> task fix it",
			Metadata: map[string]string{"conversation_id": "a:conv", "mention": "true",
				"tenant_id": tenant, "workspace_id": "tenant-home"},
		}
	}
	h.handleInboundMessage(teams("tenant-other"))
	if n := len(fl.started()); n != 0 {
		t.Fatalf("a task from another tenant started %d tasks", n)
	}
	h.handleInboundMessage(teams("tenant-home"))
	if n := len(fl.started()); n != 1 {
		t.Fatalf("control: home tenant started %d tasks, want 1", n)
	}
}

type fakeDecider struct {
	calls []string
}

func (f *fakeDecider) Decide(paneID, callID, digest string, approve bool) error {
	f.calls = append(f.calls, fmt.Sprintf("%s/%s/%s/%v", paneID, callID, digest, approve))
	return nil
}

var chatNonceShape = regexp.MustCompile(`\b[0-9a-f]{32}\b`)

// chatTaskHeld starts one task and holds one call on its pane; it returns the
// nonce the needs-you reply carried and the reply itself.
func chatTaskHeld(t *testing.T, h *HumanoidActor, adapter *captureAdapter, call chatTaskCall) (chatTaskRef, string, string) {
	t.Helper()
	ref := chatTaskRef{PaneID: call.PaneID, Branch: "chat-x-abcdef", Channel: "slack", ThreadID: ctThread}
	// The pane is a task of ctOwner's in the home workspace, as chatTaskStart
	// would have booked it (15681 MED-1: a hold answers only its task's owner).
	b := h.chatTaskBook()
	b.mu.Lock()
	b.tasks[call.PaneID] = &chatTask{ref: ref, senderID: ctOwner, workspace: "T-HOME"}
	b.mu.Unlock()
	before := len(adapter.sent)
	nonce := h.chatTaskHold(ref, call)
	if len(adapter.sent) != before+1 {
		t.Fatalf("needs-you replies = %d, want 1", len(adapter.sent)-before)
	}
	return ref, nonce, adapter.sent[before].Content
}

func TestChatTaskThreadApproveIsBoundSingleUseAndFresh(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	setup := func() (*HumanoidActor, *captureAdapter, *fakeDecider, func(time.Duration) int) {
		h, adapter, _, llm := chatTaskHumanoid(t)
		h.chatTask.Approve = "thread"
		d := &fakeDecider{}
		h.chatTaskDecide = d
		h.chatTaskNow = func() time.Time { return now }
		return h, adapter, d, llm
	}
	callA := chatTaskCall{PaneID: "pane-1", CallID: "call-a", Digest: "dig-a", Tool: "bash", Reason: "approval"}

	// The reply: a fresh nonce, the tool and the reason word, nothing else.
	h, adapter, d, llm := setup()
	_, nonce, reply := chatTaskHeld(t, h, adapter, callA)
	if !chatNonceShape.MatchString(nonce) || !strings.Contains(reply, nonce) {
		t.Fatalf("nonce %q / reply %q, want a 32-hex nonce in the reply", nonce, reply)
	}
	if !strings.Contains(reply, "bash") || !strings.Contains(reply, "approval") || strings.Contains(reply, "dig-a") {
		t.Errorf("reply %q, want tool and reason only", reply)
	}
	if _, n2, _ := chatTaskHeld(t, h, adapter, chatTaskCall{PaneID: "pane-2", CallID: "c", Digest: "d", Tool: "bash", Reason: "approval"}); n2 == nonce {
		t.Errorf("two held calls share a nonce")
	}

	// A bare approve, a stranger's and a wrong nonce decide nothing.
	h.handleInboundMessage(slackMention(ctOwner, "approve"))
	h.handleInboundMessage(slackMention("U-STRANGER", "approve "+nonce))
	h.handleInboundMessage(slackMention(ctOwner, "approve "+strings.Repeat("0", 32)))
	if len(d.calls) != 0 {
		t.Fatalf("decided %v, want nothing", d.calls)
	}
	// The owner's approve decides exactly that call, once; a replay is refused.
	h.handleInboundMessage(slackMention(ctOwner, "approve "+nonce))
	h.handleInboundMessage(slackMention(ctOwner, "approve "+nonce))
	if strings.Join(d.calls, ",") != "pane-1/call-a/dig-a/true" {
		t.Fatalf("decided %v, want pane-1/call-a/dig-a/true once", d.calls)
	}
	if n := llm(300 * time.Millisecond); n != 0 {
		t.Errorf("approve replies reached the LLM (%d prompts); they are parsed by code", n)
	}

	// Stale: older than 10 minutes.
	h, adapter, d, _ = setup()
	_, nonce, _ = chatTaskHeld(t, h, adapter, callA)
	now = now.Add(chatTaskNonceLife + time.Second)
	h.handleInboundMessage(slackMention(ctOwner, "approve "+nonce))
	if len(d.calls) != 0 {
		t.Errorf("stale nonce decided %v", d.calls)
	}

	// The call changed: the pane now holds another call; the old nonce is void.
	h, adapter, d, _ = setup()
	_, nonce, _ = chatTaskHeld(t, h, adapter, callA)
	chatTaskHeld(t, h, adapter, chatTaskCall{PaneID: "pane-1", CallID: "call-a", Digest: "dig-CHANGED", Tool: "bash", Reason: "approval"})
	h.handleInboundMessage(slackMention(ctOwner, "approve "+nonce))
	if len(d.calls) != 0 {
		t.Errorf("nonce for a changed call decided %v", d.calls)
	}

	// A held call on a pane that is no task in the book has no owner: nobody
	// decides it from a thread (15681 MED-1, fail closed).
	h, adapter, d, _ = setup()
	before := len(adapter.sent)
	stray := h.chatTaskHold(chatTaskRef{PaneID: "pane-9", Channel: "slack", ThreadID: ctThread},
		chatTaskCall{PaneID: "pane-9", CallID: "call-9", Digest: "dig-9", Tool: "bash", Reason: "approval"})
	if len(adapter.sent) != before+1 {
		t.Fatalf("needs-you replies for the stray hold = %d, want 1", len(adapter.sent)-before)
	}
	h.handleInboundMessage(slackMention(ctOwner, "approve "+stray))
	h.handleInboundMessage(slackMention(ctOwner, "deny "+stray))
	if len(d.calls) != 0 {
		t.Errorf("a hold on a pane with no task was decided: %v", d.calls)
	}

	// Deny always works, even without approve: thread.
	h, adapter, d, _ = setup()
	h.chatTask.Approve = ""
	_, nonce, _ = chatTaskHeld(t, h, adapter, callA)
	h.handleInboundMessage(slackMention(ctOwner, "approve "+nonce))
	if len(d.calls) != 0 {
		t.Errorf("approve without approve: thread decided %v", d.calls)
	}
	h.handleInboundMessage(slackMention(ctOwner, "deny "+nonce))
	if strings.Join(d.calls, ",") != "pane-1/call-a/dig-a/false" {
		t.Errorf("deny decided %v, want pane-1/call-a/dig-a/false", d.calls)
	}
}
