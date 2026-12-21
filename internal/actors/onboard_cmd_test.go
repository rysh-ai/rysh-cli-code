// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
)

// ONBOARD-2 part 3 (sprint 0.2.30 row E): `##onboard templates` lists the fixed
// three; `##onboard template <name>` refuses anything else before a pane, a
// worktree or a prompt file exists.
func TestOnboardCommandFixedNamesOnly(t *testing.T) {
	w := &WorkspaceActor{}
	var out strings.Builder
	if err := w.handleOnboardCommand(&out, "p0", []string{"templates"}); err != nil {
		t.Fatalf("templates: %v", err)
	}
	for _, n := range []string{"review-my-pr", "fix-a-bug", "nightly-report"} {
		if !strings.Contains(out.String(), n) {
			t.Errorf("templates list lacks %s: %q", n, out.String())
		}
	}
	for _, args := range [][]string{nil, {"template"}, {"template", "rm -rf"}, {"template", "fix-a-bug", "extra"}, {"start", "fix-a-bug"}} {
		out.Reset()
		if err := w.handleOnboardCommand(&out, "p0", args); err == nil {
			t.Errorf("##onboard %q accepted", args)
		}
		if w.resCounts.panes != 0 || len(w.templatePanes) != 0 {
			t.Fatalf("##onboard %q changed state", args)
		}
	}
}

// The pane's claude is a native launch (so noteAgentStarted runs, C3) that
// carries the template name to the point where the pane id exists.
func TestOnboardLaunchIsNativeAndNamesTheTemplate(t *testing.T) {
	m := onboardLaunch("a1", "sid-1", "/prompts/sid-1.md", "/wt/a1", "fix-a-bug")
	if !m.Native || m.Template != "fix-a-bug" || m.Cwd != "/wt/a1" || m.Alias != "a1" ||
		m.SessionID != "sid-1" || m.PromptFile != "/prompts/sid-1.md" || m.Retries != claudeLaunchRetries {
		t.Fatalf("launch = %+v", m)
	}
}

// ##onboard is statusAware: a template whose ##cron line was not added (here
// the job limit, which ##cron only prints) reports failure, so a script under
// set -e stops instead of believing the nightly report is scheduled.
func TestOnboardScheduleNotAddedIsAFailure(t *testing.T) {
	w := &WorkspaceActor{cron: &cronScheduler{loaded: true}}
	for i := 0; i < cron.MaxJobs; i++ {
		w.cron.jobs = append(w.cron.jobs, &cron.Job{Name: fmt.Sprintf("job-%d", i)})
	}
	var out strings.Builder
	o := &onboardOpener{w: w, out: &out, name: "nightly-report", alias: "p1"}
	if err := o.AddSchedule(context.Background(), "0 7 * * *", "write the nightly report"); err == nil {
		t.Fatalf("job limit: AddSchedule returned nil; output %q", out.String())
	}
	if len(w.cron.jobs) != cron.MaxJobs {
		t.Fatalf("jobs = %d, want %d", len(w.cron.jobs), cron.MaxJobs)
	}
}

func TestOnboardTemplatesListReportsNoFailure(t *testing.T) {
	w := newDispatchTestWorkspace(t)
	out, err := w.handleRyshCommand(nil, "", "rysh", "onboard templates", false, ryshBuiltinCmd)
	if err != nil || !strings.Contains(out, "nightly-report") {
		t.Fatalf("##onboard templates: err %v, output %q", err, out)
	}
	if _, err := w.handleRyshCommand(nil, "", "rysh", "onboard template nope", false, ryshBuiltinCmd); err == nil {
		t.Fatal("##onboard template nope reported success")
	}
}
