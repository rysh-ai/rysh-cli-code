// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// MC-1b (security-lead 5c3a1839 row 2173): ##board agent up, when the board claude's pane is back at a shell after a
// restart, brings claude back in place (boardAgentRestart) by typing the plain claude line itself, not through the
// launch handler; it asked managed.agents.allowed only, so the board claude came back unsandboxed under an org file
// that requires a sandbox. It is refused the same way, before the pane is stamped or gets any input.
func TestBoardAgentRestartRefusedByManagedAgentsSandboxRequired(t *testing.T) {
	for _, tc := range []struct {
		name     string
		org      string
		wantExec bool
	}{
		{"org requires a sandbox", "managed:\n  agents:\n    sandbox: required\n", false},
		{"control: no sandbox key", "managed:\n  agents:\n    allowed: [claude]\n", true},
	} {
		w, nc := newAnsaTestWorkspace(t)
		w.policy = managedAgentsWorkspace(t, tc.org).policy
		w.cfg.RyshDir = t.TempDir()
		w.cfg.WorkingDirectory = t.TempDir()
		inbox := recordRawSubject(t, nc, msg.T("pane", "pD", "inbox"))
		var out strings.Builder
		err := w.boardAgentRestart(&out, domain.PaneSnapshot{ID: "pD"}, "")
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
			t.Errorf("%s: board claude restarted = %v, want %v (tags %v)\n%s", tc.name, exec, tc.wantExec, inbox.tags(), out.String())
		}
		if tc.wantExec {
			continue
		}
		if stamped {
			t.Errorf("%s: a refused restart still stamped the pane (tags %v)", tc.name, inbox.tags())
		}
		if err == nil || !strings.Contains(out.String(), "managed.agents.sandbox") {
			t.Errorf("%s: the refusal does not name the org key: err %v\n%s", tc.name, err, out.String())
		}
	}
}
