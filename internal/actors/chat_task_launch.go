// SPDX-License-Identifier: Apache-2.0

package actors

// CHAT-TASK b step 2 (design out/chat-task-b-step2-design.md § 2, § 4): the
// workspace side of a chat task start, and the durable audit.

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/worktree"
)

// chatTaskBranchShape is chatTaskBranch's output; anything else never reaches
// git or a shell.
var chatTaskBranchShape = regexp.MustCompile(`^chat-[a-z0-9-]{1,32}-[0-9a-f]{6}$`)

// chatTaskLaunchPlan is what the workspace does for one MsgChatTaskStart once
// the worktree exists: the pane group, its meta and the claude launch.
type chatTaskLaunchPlan struct {
	Dir        string // the task's worktree
	PromptFile string
	Group      msg.MsgTabCreatePaneGroupInLane
	Launch     msg.MsgLaunchClaudeInPane
}

// planChatTaskStart checks the request, writes the prompt file under tmpDir
// and returns the plan. A bad request writes nothing.
func planChatTaskStart(root, tmpDir, laneID, alias string, req msg.MsgChatTaskStart) (chatTaskLaunchPlan, error) {
	if !chatTaskBranchShape.MatchString(req.Branch) {
		return chatTaskLaunchPlan{}, fmt.Errorf("chat task: branch is not a chat task branch")
	}
	if req.Agent != "claude" {
		return chatTaskLaunchPlan{}, fmt.Errorf("chat task: agent %q is not supported", req.Agent)
	}
	// C-1: exactly auto_approve off and the origin; nothing else rides along.
	if len(req.Meta) != 2 || req.Meta["rysh.auto_approve"] != "false" || req.Meta["rysh.chat_task.from"] == "" {
		return chatTaskLaunchPlan{}, fmt.Errorf("chat task: pane meta is not the chat task meta")
	}
	// os.CreateTemp: O_EXCL, mode 0600, a random name (15681 c).
	f, err := os.CreateTemp(tmpDir, "chat-task-*.txt")
	if err != nil {
		return chatTaskLaunchPlan{}, fmt.Errorf("chat task: prompt file: %w", err)
	}
	if _, err := f.WriteString(req.Prompt); err != nil {
		f.Close()
		os.Remove(f.Name())
		return chatTaskLaunchPlan{}, fmt.Errorf("chat task: prompt file: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return chatTaskLaunchPlan{}, fmt.Errorf("chat task: prompt file: %w", err)
	}
	dir := worktree.Dir(root, req.Branch)
	meta := map[string]string{
		"rysh.auto_approve":   "false",
		"rysh.chat_task.from": req.Meta["rysh.chat_task.from"],
	}
	return chatTaskLaunchPlan{
		Dir:        dir,
		PromptFile: f.Name(),
		Group: msg.MsgTabCreatePaneGroupInLane{
			LaneID: laneID, Title: req.Branch, GroupID: uuid.NewString(), WorkingDir: dir, Meta: meta,
		},
		// C-1: no ExtraArgs, so no bypass flag.
		Launch: msg.MsgLaunchClaudeInPane{
			Alias: alias, SessionID: uuid.NewString(), PromptFile: f.Name(), PromptOnce: true,
			Retries: claudeLaunchRetries, Cwd: dir, GivenName: req.Branch,
		},
	}, nil
}

const (
	chatTaskAuditMaxMsgs   = 100_000
	chatTaskAuditRetention = 90 * 24 * time.Hour
	chatTaskAuditWait      = 3 * time.Second
)

// chatTaskAuditSink stores one audit record; an error means it is not stored.
type chatTaskAuditSink interface {
	Append(rec msg.MsgChatTaskAudit) error
}

// chatTaskAuditLog is the session's durable chat task audit stream, in the
// pane_tail audit's form (humanoid_pane_tail_audit.go): file-backed,
// append-only, 90 days / 100k records, ids only.
type chatTaskAuditLog struct {
	nc      *nats.Conn
	stream  string
	subject string

	mu    sync.Mutex
	ready bool
}

func chatTaskAuditStream(session string) string {
	return "rysh-chat-task-audit-" + sanitizeStreamName(session)
}

func newChatTaskAuditLog(nc *nats.Conn, session string) *chatTaskAuditLog {
	return &chatTaskAuditLog{nc: nc, stream: chatTaskAuditStream(session), subject: msg.T("humanoid", "chat_task", "audit")}
}

func (l *chatTaskAuditLog) open() (nats.JetStreamContext, error) {
	if l == nil || l.nc == nil {
		return nil, fmt.Errorf("chat task audit: no message bus")
	}
	js, err := l.nc.JetStream(nats.MaxWait(chatTaskAuditWait))
	if err != nil {
		return nil, fmt.Errorf("chat task audit: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.ready {
		if _, err := js.StreamInfo(l.stream); err != nil {
			if _, err := js.AddStream(&nats.StreamConfig{
				Name:       l.stream,
				Subjects:   []string{l.subject},
				Storage:    nats.FileStorage,
				Retention:  nats.LimitsPolicy,
				Discard:    nats.DiscardOld,
				MaxMsgs:    chatTaskAuditMaxMsgs,
				MaxAge:     chatTaskAuditRetention,
				DenyDelete: true,
				DenyPurge:  true,
			}); err != nil {
				return nil, fmt.Errorf("chat task audit stream: %w", err)
			}
		}
		l.ready = true
	}
	return js, nil
}

// Append stores one record and returns once JetStream has it.
func (l *chatTaskAuditLog) Append(rec msg.MsgChatTaskAudit) error {
	js, err := l.open()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	data, err := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagChatTaskAudit, Payload: payload})
	if err != nil {
		return err
	}
	if _, err := js.Publish(l.subject, data); err != nil {
		return fmt.Errorf("chat task audit write: %w", err)
	}
	return nil
}

// Records returns up to limit most recent records, oldest first.
func (l *chatTaskAuditLog) Records(limit int) ([]msg.MsgChatTaskAudit, error) {
	js, err := l.open()
	if err != nil {
		return nil, err
	}
	info, err := js.StreamInfo(l.stream)
	if err != nil {
		return nil, err
	}
	last, first := info.State.LastSeq, info.State.FirstSeq
	if last == 0 || limit <= 0 {
		return nil, nil
	}
	start := first
	if last >= uint64(limit) && last-uint64(limit)+1 > start {
		start = last - uint64(limit) + 1
	}
	var out []msg.MsgChatTaskAudit
	for seq := start; seq <= last; seq++ {
		m, err := js.GetMsg(l.stream, seq)
		if err != nil {
			continue
		}
		var env msg.NATSEnvelope
		var rec msg.MsgChatTaskAudit
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != msg.TagChatTaskAudit || json.Unmarshal(env.Payload, &rec) != nil {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}
