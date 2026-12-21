// SPDX-License-Identifier: Apache-2.0

package actors

// Chat task (CHAT-TASK, design 073 § Chat task): `@rysh task <text>` from the
// owner on a gated Slack or Teams channel starts an agent pane in a new
// worktree, and the thread hears one reply per state change.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// chatTaskConfig is a humanoid profile's `chat_task` block; off by default.
type chatTaskConfig struct {
	Enabled    bool
	MaxRunning int    // 0 = default 2
	Agent      string // "" = claude
	Approve    string // "thread" lets the owner answer a held call in the thread
	// AutoApprove widens what a chat-started pane runs without asking, from
	// the classes in chatTaskApprovalClasses (security-lead 15453 D-3). The
	// profile's own auto_approve is never inherited.
	AutoApprove []string
}

// chatTaskApprovalClasses need an approval in a chat-started pane unless
// chat_task.auto_approve names them (D-3).
var chatTaskApprovalClasses = []string{"shell", "write", "network"}

// chatTaskRequest is what the launcher is asked to start.
type chatTaskRequest struct {
	Channel  string
	ThreadID string
	SenderID string
	Text     string // the task text, mention and verb removed
	Branch   string // chat-<slug>-<6 hex>
	Agent    string
	Meta     map[string]string // pane meta to set; never a policy override
	Args     []string          // extra agent argv; never a permission bypass
	// RequireApproval is the classes the pane must ask for (D-3).
	RequireApproval []string
}

// chatTaskRef names a started task.
type chatTaskRef struct {
	PaneID, PaneName, Branch string
	Channel, ThreadID        string
	// Recipient is where the adapter sends thread replies (the Slack channel
	// id, the Teams conversation); the humanoid fills it from the inbound.
	Recipient string
}

// chatTaskLauncher starts a task's worktree and pane.
type chatTaskLauncher interface {
	Start(ctx context.Context, req chatTaskRequest) (chatTaskRef, error)
}

// Task states a thread hears about.
const (
	chatTaskStarted  = "started"
	chatTaskNeedsYou = "needs you"
	chatTaskDone     = "done"
	chatTaskFailed   = "failed"
	chatTaskPR       = "pr"
)

// chatTaskCall is a chat task pane's call held by policy (C-4, C-5).
type chatTaskCall struct {
	PaneID string
	CallID string
	Digest string // digest of the held call; a changed call is a new call
	Tool   string // tool name, the only call detail the thread sees
	Reason string // needs-you reason word
}

// chatTaskDecider answers a held call of a chat task pane.
type chatTaskDecider interface {
	Decide(paneID, callID, digest string, approve bool) error
}

// chatTaskNonceLife is how long a held call's nonce may be answered (C-4).
const chatTaskNonceLife = 10 * time.Minute

// Limits on what a chat message may put into a task (D-5).
const (
	chatTaskTextMax   = 2000 // runes of task text
	chatTaskSlugMax   = 32
	chatTaskDedupeFor = time.Hour // Slack retries and reconnects fall inside it (LOW-2)
)

var chatTaskNonceShape = regexp.MustCompile(`^[0-9a-f]{32}$`)

// chatTaskState is the humanoid's chat task book: running tasks by pane, the
// event ids already seen, the states each thread heard and the held calls.
type chatTaskState struct {
	mu    sync.Mutex
	tasks map[string]*chatTask // by pane id
	seen  map[string]time.Time // channel/event id -> first seen
	said  map[string]bool      // pane id + state already replied
	holds map[string]*chatTaskHeldCall
}

type chatTask struct {
	ref       chatTaskRef
	senderID  string
	workspace string
	finished  bool
}

type chatTaskHeldCall struct {
	call    chatTaskCall
	ref     chatTaskRef
	created time.Time
}

func (h *HumanoidActor) chatTaskBook() *chatTaskState {
	h.chatTaskOnce.Do(func() {
		h.chatTasks = &chatTaskState{
			tasks: map[string]*chatTask{},
			seen:  map[string]time.Time{},
			said:  map[string]bool{},
			holds: map[string]*chatTaskHeldCall{},
		}
	})
	return h.chatTasks
}

func (h *HumanoidActor) chatTaskClock() time.Time {
	if h.chatTaskNow != nil {
		return h.chatTaskNow()
	}
	return time.Now()
}

// chatTaskWords strips the leading bot mention (Slack <@U…>, Teams
// <at>…</at>) and splits what is left on white space. The verb is the first
// word, compared by fixed code, never by the model (C-2).
func chatTaskWords(content string) (verb string, rest string, words []string) {
	s := strings.TrimSpace(content)
	for {
		switch {
		case strings.HasPrefix(s, "<@"):
			end := strings.IndexByte(s, '>')
			if end < 0 {
				return "", "", nil
			}
			s = strings.TrimSpace(s[end+1:])
			continue
		case strings.HasPrefix(s, "<at>"):
			end := strings.Index(s, "</at>")
			if end < 0 {
				return "", "", nil
			}
			s = strings.TrimSpace(s[end+len("</at>"):])
			continue
		}
		break
	}
	words = strings.Fields(s)
	if len(words) == 0 {
		return "", "", nil
	}
	verb = asciiLower(words[0])
	rest = strings.TrimSpace(s[len(words[0]):])
	return verb, rest, words
}

// asciiLower folds A-Z only, so no Unicode look-alike folds into a verb.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// chatTaskInbound handles a chat task's control input: `task <text>`, and
// `approve <nonce>` / `deny <nonce>` while a call is held. It returns true
// when the message is consumed; such a message never reaches the LLM. It runs
// before the pairing gate so a stranger's `task` in a channel opens no
// pairing request (design 073 gate 2).
func (h *HumanoidActor) chatTaskInbound(m *msg.MsgHumanoidInboundMessage) bool {
	if !h.chatTask.Enabled || !h.isAssistantProfile() || !humanoidSessionTools(h.profile, h.contacts) {
		return false
	}
	if m.ChannelType != "slack" && m.ChannelType != "teams" {
		return false
	}
	verb, rest, words := chatTaskWords(m.Content)
	switch verb {
	case "task":
		return h.chatTaskStart(m, rest)
	case "approve", "deny":
		return h.chatTaskDecision(m, verb, words)
	}
	return false
}

// chatTaskRefusal is why a message starts nothing ("" = it may).
func (h *HumanoidActor) chatTaskRefusal(m *msg.MsgHumanoidInboundMessage) string {
	md := m.Metadata
	if md == nil {
		return "no metadata"
	}
	// D-2: new human messages only.
	if md["bot_id"] != "" || md["subtype"] != "" || md["edited"] == "true" {
		return "not a new human message"
	}
	if md["mention"] != "true" && md["direct_message"] != "true" {
		return "not addressed"
	}
	// D-1 / C-3: the paired id on a gated channel, in the bot's own
	// workspace, compared exactly.
	if gated, _ := h.channelPairingGate(m.ChannelType); !gated {
		return "channel not gated"
	}
	if !h.pairingAllowed(m.ChannelType, m.SenderID) {
		return "sender not paired"
	}
	home := md["workspace_id"] // set by the adapter from the bot install
	if home == "" {
		return "no home workspace"
	}
	switch m.ChannelType {
	case "slack":
		if md["external"] == "true" || md["team_id"] != home || md["user_team"] != home {
			return "workspace"
		}
	case "teams":
		if md["tenant_id"] != home {
			return "tenant"
		}
	}
	return ""
}

// chatTaskFirstSeen records the event id and reports whether it is new (D-2,
// LOW-2). An event with no id cannot be a replay we know of.
func (h *HumanoidActor) chatTaskFirstSeen(m *msg.MsgHumanoidInboundMessage) bool {
	id := ""
	for _, k := range []string{"ts", "event_id", "activity_id"} {
		if id = m.Metadata[k]; id != "" {
			break
		}
	}
	if id == "" {
		return true
	}
	key := m.ChannelType + "/" + m.Metadata["channel"] + m.Metadata["conversation_id"] + "/" + id
	b := h.chatTaskBook()
	now := h.chatTaskClock()
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, at := range b.seen {
		if now.Sub(at) > chatTaskDedupeFor {
			delete(b.seen, k)
		}
	}
	if _, dup := b.seen[key]; dup {
		return false
	}
	b.seen[key] = now
	return true
}

func (h *HumanoidActor) chatTaskStart(m *msg.MsgHumanoidInboundMessage, text string) bool {
	if why := h.chatTaskRefusal(m); why != "" {
		switch {
		case why == "not addressed":
			return false // not said to rysh: an ordinary message
		case why == "sender not paired" && m.Metadata["direct_message"] == "true":
			return false // a DM goes through the pairing gate as today
		}
		_ = h.chatTaskAudit("refused", m, "", "", why)
		return true // nothing starts and nobody hears back (G5)
	}
	if !h.chatTaskFirstSeen(m) {
		_ = h.chatTaskAudit("refused", m, "", "", "replay")
		return true
	}
	ref := chatTaskRef{Channel: m.ChannelType, ThreadID: m.ThreadID, Recipient: chatTaskRecipient(m)}
	text = chatTaskClean(text, chatTaskTextMax)
	if text == "" {
		h.chatTaskReply(ref, "task needs a text: @rysh task <what to do>")
		return true
	}
	limit := h.chatTask.MaxRunning
	if limit <= 0 {
		limit = 2
	}
	b := h.chatTaskBook()
	b.mu.Lock()
	running := 0
	for _, t := range b.tasks {
		if !t.finished {
			running++
		}
	}
	b.mu.Unlock()
	if running >= limit {
		_ = h.chatTaskAudit("refused", m, "", "", "max_running")
		h.chatTaskReply(ref, fmt.Sprintf("not started: %d chat tasks are running (max_running %d)", running, limit))
		return true
	}
	if h.chatTaskLaunch == nil {
		_ = h.chatTaskAudit("refused", m, "", "", "no launcher")
		h.chatTaskReply(ref, "not started: chat tasks are not available in this session")
		return true
	}
	agent := h.chatTask.Agent
	if agent == "" {
		agent = "claude"
	}
	req := chatTaskRequest{
		Channel:  m.ChannelType,
		ThreadID: m.ThreadID,
		SenderID: m.SenderID,
		Text:     text,
		Branch:   chatTaskBranch(text),
		Agent:    agent,
		// C-1: auto_approve off on the pane, whatever any default says.
		Meta: map[string]string{
			"rysh.auto_approve":   "false",
			"rysh.chat_task.from": m.ChannelType + ":" + m.SenderID,
		},
		RequireApproval: h.chatTaskRequireApproval(),
	}
	// Fail closed: a start that cannot be recorded does not happen (C-6).
	if err := h.chatTaskAudit("starting", m, "", "", ""); err != nil {
		h.chatTaskReply(ref, "not started: the audit record could not be stored")
		return true
	}
	started, err := h.chatTaskLaunch.Start(context.Background(), req)
	if err != nil {
		_ = h.chatTaskAudit("refused", m, "", "", "launch failed")
		slog.Warn("humanoid: chat task launch failed", "name", h.name, "err", err)
		h.chatTaskReply(ref, chatTaskFailed+": the task pane did not start")
		return true
	}
	started.Channel, started.ThreadID, started.Recipient = ref.Channel, ref.ThreadID, ref.Recipient
	b.mu.Lock()
	b.tasks[started.PaneID] = &chatTask{ref: started, senderID: m.SenderID, workspace: m.Metadata["workspace_id"]}
	b.said[started.PaneID+"\x00"+chatTaskStarted] = true
	b.mu.Unlock()
	_ = h.chatTaskAudit("start", m, started.PaneID, "", "")
	line := fmt.Sprintf("%s: pane %s, branch %s", chatTaskStarted, started.PaneName, started.Branch)
	if w := h.chatTaskWidened(); len(w) > 0 {
		line += "; auto-approve: " + strings.Join(w, ", ")
	}
	h.chatTaskReply(started, line)
	return true
}

// chatTaskRequireApproval is chatTaskApprovalClasses minus what
// chat_task.auto_approve widens (D-3); the profile's auto_approve is never read.
func (h *HumanoidActor) chatTaskRequireApproval() []string {
	widened := map[string]bool{}
	for _, c := range h.chatTask.AutoApprove {
		widened[c] = true
	}
	var out []string
	for _, c := range chatTaskApprovalClasses {
		if !widened[c] {
			out = append(out, c)
		}
	}
	return out
}

// chatTaskWidened is the known classes chat_task.auto_approve lifts.
func (h *HumanoidActor) chatTaskWidened() []string {
	var out []string
	for _, c := range chatTaskApprovalClasses {
		for _, w := range h.chatTask.AutoApprove {
			if w == c {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// chatTaskClean keeps printable runes (white space becomes one space) and
// caps the result (D-5).
func chatTaskClean(s string, max int) string {
	var b strings.Builder
	n, space := 0, false
	for _, r := range s {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			space = b.Len() > 0
			continue
		}
		if n >= max {
			break
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// chatTaskBranch is chat-<slug>-<6 hex>: the slug is at most 32 runes of
// [a-z0-9-] from the task text, the hex from crypto/rand.
func chatTaskBranch(text string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(text) {
		if b.Len() >= chatTaskSlugMax {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
			continue
		}
		dash = true
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > chatTaskSlugMax {
		slug = strings.TrimRight(slug[:chatTaskSlugMax], "-")
	}
	if slug == "" {
		slug = "task"
	}
	return "chat-" + slug + "-" + chatTaskHex(3)
}

func chatTaskHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic("crypto/rand: " + err.Error()) // never on a supported OS
	}
	return hex.EncodeToString(buf)
}

func chatTaskRecipient(m *msg.MsgHumanoidInboundMessage) string {
	if m.Metadata == nil {
		return ""
	}
	if c := m.Metadata["channel"]; c != "" {
		return c
	}
	return m.Metadata["conversation_id"]
}

// chatTaskReply sends one line to the task's thread through the adapter.
func (h *HumanoidActor) chatTaskReply(ref chatTaskRef, text string) {
	adapter, ok := h.adapters[ref.Channel]
	if !ok {
		return
	}
	out := channels.OutboundMessage{RecipientID: ref.Recipient, Content: text, ThreadID: ref.ThreadID}
	if err := adapter.Send(context.Background(), out); err != nil {
		slog.Warn("humanoid: chat task reply failed", "name", h.name, "channel", ref.Channel, "err", err)
	}
}

// chatTaskAudit logs a start, refusal, approve or deny with platform ids only,
// never the text (D-6, C-6).
func (h *HumanoidActor) chatTaskAudit(event string, m *msg.MsgHumanoidInboundMessage, pane, nonce, why string) error {
	md := m.Metadata
	slog.Info("humanoid: chat task audit", "name", h.name, "event", event,
		"platform", m.ChannelType, "workspace", md["workspace_id"], "team", md["team_id"]+md["tenant_id"],
		"user", m.SenderID, "pane", pane, "nonce", nonce, "why", why)
	if h.chatTaskAuditLog == nil {
		return nil
	}
	err := h.chatTaskAuditLog.Append(msg.MsgChatTaskAudit{
		Humanoid: h.name, Event: event, Platform: m.ChannelType, Workspace: md["workspace_id"],
		Team: md["team_id"] + md["tenant_id"], User: m.SenderID, PaneID: pane, Nonce: nonce, Why: why,
		Time: time.Now().UTC(),
	})
	if err != nil {
		slog.Warn("humanoid: chat task audit not stored", "name", h.name, "event", event, "err", err)
	}
	return err
}

// chatTaskRefFor fills a ref's thread and recipient from the task it names.
func (h *HumanoidActor) chatTaskRefFor(ref chatTaskRef) chatTaskRef {
	b := h.chatTaskBook()
	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := b.tasks[ref.PaneID]; ok {
		if ref.Recipient == "" {
			ref.Recipient = t.ref.Recipient
		}
		if ref.ThreadID == "" {
			ref.ThreadID = t.ref.ThreadID
		}
		if ref.Channel == "" {
			ref.Channel = t.ref.Channel
		}
	}
	return ref
}

// chatTaskHold tells the task's thread that call is held and returns the
// single-use nonce (32 lowercase hex, crypto/rand) the owner answers with:
// "approve <nonce>" or "deny <nonce>". The reply shows the tool name and the
// reason word only (C-4). A new hold for the same call voids the old nonce.
func (h *HumanoidActor) chatTaskHold(ref chatTaskRef, call chatTaskCall) string {
	ref = h.chatTaskRefFor(ref)
	nonce := chatTaskHex(16)
	b := h.chatTaskBook()
	b.mu.Lock()
	for n, held := range b.holds {
		if held.call.PaneID == call.PaneID && held.call.CallID == call.CallID {
			delete(b.holds, n)
		}
	}
	b.holds[nonce] = &chatTaskHeldCall{call: call, ref: ref, created: h.chatTaskClock()}
	b.mu.Unlock()
	how := "reply \"deny " + nonce + "\" here, or answer at the pane"
	if h.chatTask.Approve == "thread" {
		how = "reply \"approve " + nonce + "\" or \"deny " + nonce + "\""
	}
	h.chatTaskReply(ref, fmt.Sprintf("%s: %s (%s); %s",
		chatTaskNeedsYou, chatTaskClean(call.Tool, 64), chatTaskClean(call.Reason, 32), how))
	return nonce
}

// chatTaskDecision answers a held call from its thread: only `approve
// <nonce>` / `deny <nonce>`, only by the task's owner, only in the thread the
// nonce went to, once, within chatTaskNonceLife. Approve also needs
// chat_task.approve: thread; deny always works (C-4, C-5, D-4).
func (h *HumanoidActor) chatTaskDecision(m *msg.MsgHumanoidInboundMessage, verb string, words []string) bool {
	b := h.chatTaskBook()
	ref := chatTaskRef{Channel: m.ChannelType, ThreadID: m.ThreadID, Recipient: chatTaskRecipient(m)}
	b.mu.Lock()
	inThread := 0
	for _, held := range b.holds {
		if held.ref.Channel == m.ChannelType && held.ref.ThreadID == m.ThreadID {
			inThread++
		}
	}
	b.mu.Unlock()
	if inThread == 0 {
		return false // no held call here: an ordinary message
	}
	if why := h.chatTaskRefusal(m); why != "" {
		_ = h.chatTaskAudit("refused", m, "", "", why)
		return why != "sender not paired" || m.Metadata["direct_message"] != "true"
	}
	if !h.chatTaskFirstSeen(m) {
		return true
	}
	if len(words) != 2 || !chatTaskNonceShape.MatchString(words[1]) {
		_ = h.chatTaskAudit("refused", m, "", "", "no nonce")
		h.chatTaskReply(ref, "decided nothing: reply \""+verb+" <code>\" with the code of the call you mean")
		return true
	}
	nonce := words[1]
	now := h.chatTaskClock()
	b.mu.Lock()
	held, ok := b.holds[nonce]
	why := ""
	switch {
	case !ok:
		why = "unknown nonce"
	case held.ref.Channel != m.ChannelType || held.ref.ThreadID != m.ThreadID:
		why = "other thread"
	case now.Sub(held.created) > chatTaskNonceLife:
		why = "stale"
		delete(b.holds, nonce)
	}
	if why == "" {
		// No task in the book = no owner: fail closed (15681 MED-1).
		if t, known := b.tasks[held.call.PaneID]; !known ||
			t.senderID != m.SenderID || t.workspace != m.Metadata["workspace_id"] {
			why = "not the task owner"
		}
	}
	approve := verb == "approve"
	if why == "" && approve && h.chatTask.Approve != "thread" {
		why = "approve: thread is off"
	}
	if why == "" && h.chatTaskDecide == nil {
		why = "no decider"
	}
	if why == "" {
		delete(b.holds, nonce) // single use
	}
	b.mu.Unlock()
	if why != "" {
		_ = h.chatTaskAudit("refused", m, "", "", why) // no live nonce in a refusal line (15681 LOW-1)
		h.chatTaskReply(ref, "decided nothing ("+why+")")
		return true
	}
	// An approve that cannot be recorded is not given; a deny still is (C-6).
	if err := h.chatTaskAudit(verb+"-asked", m, held.call.PaneID, "", ""); err != nil && approve {
		h.chatTaskReply(ref, "decided nothing (the audit record could not be stored); answer at the pane")
		return true
	}
	if err := h.chatTaskDecide.Decide(held.call.PaneID, held.call.CallID, held.call.Digest, approve); err != nil {
		_ = h.chatTaskAudit("refused", m, held.call.PaneID, nonce, "decide failed")
		h.chatTaskReply(ref, "decided nothing: the call is no longer held")
		return true
	}
	_ = h.chatTaskAudit(verb, m, held.call.PaneID, nonce, "")
	h.chatTaskReply(ref, verb+"d: "+chatTaskClean(held.call.Tool, 64))
	return true
}

// chatTaskEvent tells the task's thread about a state change, once per state.
// done and failed end the task, so it no longer counts against max_running.
func (h *HumanoidActor) chatTaskEvent(ref chatTaskRef, state, detail string) {
	ref = h.chatTaskRefFor(ref)
	b := h.chatTaskBook()
	b.mu.Lock()
	key := ref.PaneID + "\x00" + state
	if b.said[key] {
		b.mu.Unlock()
		return
	}
	b.said[key] = true
	if t, ok := b.tasks[ref.PaneID]; ok && (state == chatTaskDone || state == chatTaskFailed) {
		t.finished = true
	}
	b.mu.Unlock()
	line := state
	switch {
	case state == chatTaskPR:
		line = "PR " + chatTaskClean(detail, 512)
	case detail != "":
		line += ": " + chatTaskClean(detail, 32)
	}
	h.chatTaskReply(ref, line)
}
