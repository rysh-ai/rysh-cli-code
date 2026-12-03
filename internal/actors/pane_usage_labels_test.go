// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CF: what a pane tells the ledger it runs and works on.
func TestPaneUsageLabels(t *testing.T) {
	for name, c := range map[string]struct {
		meta map[string]string
		want msg.MsgUsagePaneLabels
	}{
		"nothing":             {nil, msg.MsgUsagePaneLabels{PaneID: "p"}},
		"agent only":          {map[string]string{metaAgentKind: "claude"}, msg.MsgUsagePaneLabels{PaneID: "p", Agent: "claude"}},
		"task meta wins":      {map[string]string{metaAgentKind: "codex", metaUsageTask: "fix-login", metaClaudeSessionID: "s-1"}, msg.MsgUsagePaneLabels{PaneID: "p", Agent: "codex", Task: "fix-login"}},
		"else claude session": {map[string]string{metaAgentKind: "claude", metaClaudeSessionID: "s-1"}, msg.MsgUsagePaneLabels{PaneID: "p", Agent: "claude", Task: "claude:s-1"}},
		"blank task ignored":  {map[string]string{metaUsageTask: "  ", metaClaudeSessionID: "s-2"}, msg.MsgUsagePaneLabels{PaneID: "p", Task: "claude:s-2"}},
		"long label cut":      {map[string]string{metaUsageTask: string(make([]byte, 0)) + "x234567890123456789012345678901234567890123456789012345678901234567890"}, msg.MsgUsagePaneLabels{PaneID: "p", Task: "x234567890123456789012345678901234567890123456789012345678901234"}},
	} {
		if got := paneUsageLabels("p", c.meta); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// The pane sends its labels only when they change (meta is written often).
func TestPaneUsageLabelsSentOnChangeOnly(t *testing.T) {
	var sent []msg.MsgUsagePaneLabels
	p := &PaneActor{id: "p", meta: map[string]string{}}
	send := func(l *msg.MsgUsagePaneLabels) error { sent = append(sent, *l); return nil }
	p.noteUsageLabels(send) // nothing yet: nothing sent
	p.meta[metaAgentKind] = "claude"
	p.noteUsageLabels(send)
	p.meta["fleet.role"] = "worker" // not a label key
	p.noteUsageLabels(send)
	p.meta[metaUsageTask] = "fix-login"
	p.noteUsageLabels(send)
	delete(p.meta, metaAgentKind)
	delete(p.meta, metaUsageTask)
	p.noteUsageLabels(send) // cleared: sent once, empty
	if len(sent) != 3 || sent[0].Agent != "claude" || sent[1].Task != "fix-login" || sent[2] != (msg.MsgUsagePaneLabels{PaneID: "p"}) {
		t.Fatalf("sent = %+v", sent)
	}
}
