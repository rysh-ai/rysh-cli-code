// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CF (R19): a pane tells the usage ledger which agent it runs and which task
// it works on, so the ledger can show cost per agent and per task. Labels
// only: the agent kind, a task label the user (or a tool) set with
// `##pane meta task <label>`, else the pane's Claude session.

// metaUsageTask is the pane meta key naming the pane's current task.
const metaUsageTask = "task"

// maxUsageLabel bounds a label; the ledger keys and the CSV carry it.
const maxUsageLabel = 64

// usageLabel trims the label and cuts it on a rune boundary at no more than
// maxUsageLabel bytes.
func usageLabel(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxUsageLabel {
		return s
	}
	cut := maxUsageLabel
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// paneUsageLabels is the labels a pane with this meta sends.
func paneUsageLabels(paneID string, meta map[string]string) msg.MsgUsagePaneLabels {
	l := msg.MsgUsagePaneLabels{PaneID: paneID, Agent: usageLabel(meta[metaAgentKind]), Task: usageLabel(meta[metaUsageTask])}
	if l.Task == "" {
		if s := usageLabel(meta[metaClaudeSessionID]); s != "" {
			l.Task = usageLabel("claude:" + s)
		}
	}
	return l
}

// noteUsageLabels sends the pane's labels when they changed since the last
// send (meta is written often; most writes are other keys).
func (p *PaneActor) noteUsageLabels(send func(*msg.MsgUsagePaneLabels) error) {
	l := paneUsageLabels(p.id, p.meta)
	last := p.usageLabels
	if last.PaneID == "" {
		last.PaneID = p.id
	}
	if l == last {
		return
	}
	if err := send(&l); err == nil {
		p.usageLabels = l
	}
}
