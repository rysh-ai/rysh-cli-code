// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/taskboard"
)

// TB: ##task over a real (embedded) JetStream.
func TestTaskCommandClaimAndHandoff(t *testing.T) {
	nc := newABLATestNATS(t)
	w := &WorkspaceActor{cfg: config.Config{}, nc: nc, sessionName: "tb", pub: msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())}
	run := func(pane string, args ...string) (string, error) {
		var out strings.Builder
		err := w.handleTaskCommand(&out, pane, args)
		return out.String(), err
	}
	if _, err := run("pA", "add", "fix", "login", "--", "ask", "@carol"); err != nil {
		t.Fatal(err)
	}
	js, _ := run("pA", "list", "--json")
	var list []taskboard.Task
	if err := json.Unmarshal([]byte(strings.TrimSpace(js)), &list); err != nil || len(list) != 1 {
		t.Fatalf("list --json: %q %v", js, err)
	}
	id := list[0].ID
	if list[0].Title != "fix login" || list[0].Body != "ask @carol" || list[0].Mentions[0] != "carol" {
		t.Fatalf("task %+v", list[0])
	}
	if _, err := run("pA", "claim", id); err != nil {
		t.Fatal(err)
	}
	if _, err := run("pB", "claim", id); err == nil || !strings.Contains(err.Error(), "already claimed by pane:pA") {
		t.Fatalf("second claim: %v", err)
	}
	if _, err := run("pB", "done", id); err == nil {
		t.Fatal("only the claimant may finish")
	}
	if _, err := run("pA", "handoff", id, "@dave", "your turn"); err != nil {
		t.Fatal(err)
	}
	if _, err := run("pB", "claim", id); err == nil || !strings.Contains(err.Error(), "offered to user:dave") {
		t.Fatalf("an offered task must refuse others: %v", err)
	}
	mine, _ := run("pB", "list", "--mine")
	if strings.Contains(mine, id) {
		t.Fatalf("--mine for pB lists a task offered to dave:\n%s", mine)
	}
	if _, err := run("pA", "bogus"); err == nil {
		t.Fatal("unknown subcommand must fail")
	}
}
