// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// MC-1 (security-lead 5c3a1839 row 2168, v0.2.30 HOLD): managed.agents.sandbox: required was not applied on the
// launch every rysh-made claude passes (##pane new --claude, chat tasks, crew, fleet, the board): the handler asked
// managed.agents.allowed only and typed the plain claude line, so the claude started unsandboxed under an org file
// that requires a sandbox. That launch has no sandbox, so a required sandbox, or one whose need cannot be read,
// refuses it before the pane is stamped or gets any input.
func TestLaunchClaudeInPaneRefusedWhenASandboxIsRequired(t *testing.T) {
	for _, tc := range []struct {
		name     string
		org      string
		wantExec bool
	}{
		{"org requires a sandbox", "managed:\n  agents:\n    sandbox: required\n", false},
		{"org requires a sandbox, claude allowed", "managed:\n  agents:\n    allowed: [claude]\n    sandbox: required\n", false},
		{"control: no sandbox key", "managed:\n  agents:\n    allowed: [claude]\n", true},
	} {
		w, nc := newAnsaTestWorkspace(t)
		w.policy = managedAgentsWorkspace(t, tc.org).policy
		w.cfg.RyshDir = t.TempDir()
		inbox := recordRawSubject(t, nc, msg.T("pane", "pD", "inbox"))
		w.handleLaunchClaudeInPane(&msg.MsgLaunchClaudeInPane{Alias: "pD", SessionID: "c0000000-0000-4000-8000-0000000000dd", Native: true})
		settle(t, nc)
		exec, stamped := false, false
		for _, tag := range inbox.tags() {
			switch tag {
			case msg.TagPaneExecShell:
				exec = true
			case msg.TagPaneSetMeta:
				stamped = true
			}
		}
		if exec != tc.wantExec {
			t.Errorf("%s: claude launched = %v, want %v (tags %v)", tc.name, exec, tc.wantExec, inbox.tags())
		}
		if !tc.wantExec && stamped {
			t.Errorf("%s: a refused launch still stamped the pane (tags %v)", tc.name, inbox.tags())
		}
	}
}

// The refusal names the org key, so the human knows why and what starts it (##claude --sandbox).
func TestLaunchClaudeInPaneSandboxRefusalSaysWhy(t *testing.T) {
	w, nc := newAnsaTestWorkspace(t)
	w.policy = managedAgentsWorkspace(t, "managed:\n  agents:\n    sandbox: required\n").policy
	w.cfg.RyshDir = t.TempDir()
	w.handleLaunchClaudeInPane(&msg.MsgLaunchClaudeInPane{Alias: "pD", SessionID: "c0000000-0000-4000-8000-0000000000de"})
	settle(t, nc)
	if w.ryshFail == nil || !strings.Contains(w.ryshFail.Error(), "managed.agents.sandbox") {
		t.Fatalf("the refusal does not name the org key: %v", w.ryshFail)
	}
}
