// SPDX-License-Identifier: Apache-2.0

package msg

import "time"

// CHAT-TASK b step 2 (design 073 § Chat task; out/chat-task-b-step2-design.md):
// the humanoid asks the workspace to start a chat task's worktree pane, and
// records each start, refusal, approve and deny in a durable audit.

// MsgChatTaskStart asks the workspace for a worktree pane running the agent.
type MsgChatTaskStart struct {
	Branch string            `json:"branch"`
	Prompt string            `json:"prompt"`
	Meta   map[string]string `json:"meta,omitempty"`
	Agent  string            `json:"agent"`
	// RequireApproval is the classes the pane must ask for (D-3).
	RequireApproval []string `json:"require_approval,omitempty"`
}

// MsgChatTaskStarted answers MsgChatTaskStart.
type MsgChatTaskStarted struct {
	PaneID   string `json:"pane_id,omitempty"`
	PaneName string `json:"pane_name,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Error    string `json:"error,omitempty"`
}

// TagChatTaskAudit tags a chat task audit record (D-6, C-6).
const TagChatTaskAudit = "chat_task_audit"

// MsgChatTaskAudit is one chat task audit record: ids and the gate word only,
// never the task text or a call's description.
type MsgChatTaskAudit struct {
	Humanoid  string    `json:"humanoid"`
	Event     string    `json:"event"`
	Platform  string    `json:"platform"`
	Workspace string    `json:"workspace"`
	Team      string    `json:"team"`
	User      string    `json:"user"`
	PaneID    string    `json:"pane_id"`
	Nonce     string    `json:"nonce"`
	Why       string    `json:"why"`
	Time      time.Time `json:"time"`
}
