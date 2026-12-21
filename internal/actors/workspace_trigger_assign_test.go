// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/trigger"
)

// TICKET-ASSIGN: ##trigger add --assignee stores the user in the source spec,
// show names it, and it follows the same refusals as --label.
func TestTriggerAddAssigneeStoresSpecAndShows(t *testing.T) {
	w := newTriggerWorkspace(t)
	addTrigger(t, w, `trigger add gha --source github-issues --assignee rysh-bot @fixer go`)
	s, ok := trigger.ReadSpec(w.triggerDir(), "gha")
	if !ok || s.Assignee != "rysh-bot" || s.Label != "" {
		t.Fatalf("spec = %+v (ok %v), want assignee rysh-bot", s, ok)
	}
	if show := triggerCmd(w, `trigger show gha`); !strings.Contains(show, "assignee rysh-bot") {
		t.Errorf("show does not name the assignee: %q", show)
	}
	for _, cmd := range []string{
		`trigger add both --source github-issues --label agent --assignee rysh-bot go`,
		`trigger add nosrc --assignee rysh-bot go`,
		`trigger add gl --source gitlab-issues --assignee rysh-bot go`,
	} {
		if out := triggerCmd(w, cmd); !strings.Contains(out, "[trigger]") || strings.Contains(out, "added") {
			t.Errorf("%q was not refused: %q", cmd, out)
		}
	}
	if out := triggerCmd(w, `trigger add nosrc2 --assignee rysh-bot go`); !strings.Contains(out, "--assignee") {
		t.Errorf("no-source refusal does not name --assignee: %q", out)
	}
}
