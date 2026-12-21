// SPDX-License-Identifier: Apache-2.0

package actors

// CHAT-TASK b step 2 (design out/chat-task-b-step2-design.md): the profile's
// chat_task block, the hold source and the decider over the pane approval
// subjects.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"sync"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/teamapprove"
)

const chatTaskMaxRunningCap = 5

// chatTaskYAML is the skill file's `chat_task:` block.
type chatTaskYAML struct {
	Enabled     bool     `yaml:"enabled"`
	MaxRunning  int      `yaml:"max_running"`
	Agent       string   `yaml:"agent"`
	Approve     string   `yaml:"approve"`
	AutoApprove []string `yaml:"auto_approve"`
}

// chatTaskFromYAML turns the block into the actor's config and the load
// warnings for values it dropped. nil = off.
func chatTaskFromYAML(y *chatTaskYAML) (chatTaskConfig, []string) {
	if y == nil || !y.Enabled {
		return chatTaskConfig{}, nil
	}
	var warn []string
	if y.Agent != "" && y.Agent != "claude" {
		return chatTaskConfig{}, []string{fmt.Sprintf("chat_task.agent %q: only claude is supported; chat tasks are off", y.Agent)}
	}
	c := chatTaskConfig{Enabled: true, Agent: "claude", MaxRunning: y.MaxRunning}
	if c.MaxRunning < 0 || c.MaxRunning > chatTaskMaxRunningCap {
		warn = append(warn, fmt.Sprintf("chat_task.max_running %d: not in 1..%d; using 2", y.MaxRunning, chatTaskMaxRunningCap))
		c.MaxRunning = 2
	}
	if c.MaxRunning == 0 {
		c.MaxRunning = 2
	}
	switch y.Approve {
	case "", "thread":
		c.Approve = y.Approve
	default:
		warn = append(warn, fmt.Sprintf("chat_task.approve %q: only \"thread\" is known; approve from the thread is off", y.Approve))
	}
	for _, a := range y.AutoApprove {
		known := false
		for _, k := range chatTaskApprovalClasses {
			known = known || a == k
		}
		if !known {
			warn = append(warn, fmt.Sprintf("chat_task.auto_approve %q: not one of shell, write, network; dropped", a))
			continue
		}
		c.AutoApprove = append(c.AutoApprove, a)
	}
	return c, warn
}

// chatTaskApprovals keeps the open approval requests of chat task panes and
// answers one only while it is open with the same digest (C-4, C-5).
type chatTaskApprovals struct {
	mu   sync.Mutex
	open map[string]string // pane id + request id -> digest
	send func(subject string, m any) error
}

func newChatTaskApprovals(send func(subject string, m any) error) *chatTaskApprovals {
	return &chatTaskApprovals{open: map[string]string{}, send: send}
}

// Opened records a pane's approval request and returns its digest.
func (a *chatTaskApprovals) Opened(paneID string, req msg.MsgApprovalRequest) string {
	d := chatTaskDigest(req)
	a.mu.Lock()
	a.open[chatTaskApprovalKey(paneID, req.RequestID)] = d
	a.mu.Unlock()
	return d
}

// Closed forgets a request the pane answered some other way.
func (a *chatTaskApprovals) Closed(paneID, requestID string) {
	a.mu.Lock()
	delete(a.open, chatTaskApprovalKey(paneID, requestID))
	a.mu.Unlock()
}

func chatTaskApprovalKey(paneID, requestID string) string {
	return strconv.Itoa(len(paneID)) + ":" + paneID + "/" + requestID
}

// chatTaskDigest is sha256 hex over the type and the description, each
// length-prefixed so no bytes can move across the boundary (15681 b).
func chatTaskDigest(req msg.MsgApprovalRequest) string {
	h := sha256.New()
	for _, f := range []string{string(req.Type), req.Description} {
		fmt.Fprintf(h, "%d:%s;", len(f), f)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Decide answers an open request with the same digest on its pane's
// approval.response subject.
func (a *chatTaskApprovals) Decide(paneID, callID, digest string, approve bool) error {
	key := chatTaskApprovalKey(paneID, callID)
	a.mu.Lock()
	d, ok := a.open[key]
	if !ok || d != digest {
		a.mu.Unlock()
		return fmt.Errorf("chat task: no open approval %s on pane %s with that digest", callID, paneID)
	}
	delete(a.open, key) // one answer per request
	a.mu.Unlock()
	decision := msg.DecisionNo
	if approve {
		decision = msg.DecisionYes
	}
	return a.send(msg.T("pane", paneID, "approval", "response"),
		&msg.MsgApprovalResponse{RequestID: callID, Decision: decision})
}

// chatTaskApprovalRequest turns an approval request on a chat task pane into
// a needs-you reply with a nonce in the task's thread.
func (h *HumanoidActor) chatTaskApprovalRequest(paneID string, req msg.MsgApprovalRequest) {
	kind := teamapprove.Kind(req.Type)
	if kind == "" {
		return // questions and choices are answered at the pane
	}
	b := h.chatTaskBook()
	b.mu.Lock()
	t, ok := b.tasks[paneID]
	live := ok && !t.finished
	b.mu.Unlock()
	if !live {
		return
	}
	digest := chatTaskDigest(req)
	if a, ok := h.chatTaskDecide.(*chatTaskApprovals); ok {
		digest = a.Opened(paneID, req)
	}
	h.chatTaskHold(chatTaskRef{PaneID: paneID}, chatTaskCall{PaneID: paneID, CallID: req.RequestID,
		Digest: digest, Tool: kind, Reason: "approval"})
}
