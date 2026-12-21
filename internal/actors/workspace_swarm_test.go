// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/autoplan"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/taskboard"
)

// SWARM b (sprint 0.2.30 row D, design 141): ##swarm end to end with a fake
// planner seat and a fake ##task start. RED on purpose: workspace_swarm.go is
// names only.

type swarmPlannerScript struct{ answers []string }

func (s *swarmPlannerScript) Ask(context.Context, string) (string, error) {
	if len(s.answers) == 0 {
		return "", errors.New("planner script exhausted")
	}
	a := s.answers[0]
	s.answers = s.answers[1:]
	return a, nil
}

const swarmThreeParts = `{"parts":[
 {"id":1,"title":"api","do":"add the route","done_when":"route test passes","scope":["internal/api/"]},
 {"id":2,"title":"web","do":"add the page","done_when":"page test passes","scope":["web/src/pages/"]},
 {"id":3,"title":"docs","do":"document it","done_when":"docs build","scope":["docs/"]}],
 "merge":"combine the three branches and run the api and web tests"}`

type swarmEnv struct {
	w       *WorkspaceActor
	started []string
}

func newSwarmEnv(t *testing.T, answers ...string) *swarmEnv {
	t.Helper()
	nc := newABLATestNATS(t)
	e := &swarmEnv{}
	e.w = &WorkspaceActor{
		cfg: config.Config{WorkingDirectory: checkpointRepo(t), RyshDir: t.TempDir()}, nc: nc, sessionName: "sw",
		pub:          msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry()),
		swarmPlanner: func() autoplan.Planner { return &swarmPlannerScript{answers: answers} },
		swarmStart: func(_ *strings.Builder, _, _, id string) error {
			e.started = append(e.started, id)
			return nil
		},
		swarmInline: true,
	}
	return e
}

func (e *swarmEnv) run(pane string, args ...string) (string, error) {
	var out strings.Builder
	err := e.w.handleSwarmCommand(&out, pane, args)
	return out.String(), err
}

func (e *swarmEnv) task(pane string, args ...string) error {
	var out strings.Builder
	return e.w.handleTaskCommand(&out, pane, args)
}

func (e *swarmEnv) board(t *testing.T) []taskboard.Task {
	t.Helper()
	s, err := e.w.taskStore()
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestSwarmCommandMakesOneStartedTaskPerPart(t *testing.T) {
	e := newSwarmEnv(t, swarmThreeParts)
	if _, err := e.run("pA", "3", "--review", "pane:p7", "ship", "the", "route"); err != nil {
		t.Fatalf("##swarm: %v", err)
	}
	list := e.board(t)
	if len(list) != 3 {
		t.Fatalf("board has %d tasks, want 3: %+v", len(list), list)
	}
	titles := map[string]bool{}
	for _, tk := range list {
		titles[tk.Title] = true
		if tk.State != taskboard.StateClaimed || tk.ClaimedBy != "pane:pA" || len(tk.Repos) != 1 {
			t.Errorf("task %s: state %s by %q repos %d; want claimed by pane:pA with the session repo", tk.ID, tk.State, tk.ClaimedBy, len(tk.Repos))
		}
		if !strings.Contains(tk.Body, "Scope (change only these paths)") {
			t.Errorf("task %s body lacks its scope: %q", tk.ID, tk.Body)
		}
	}
	if !titles["api"] || !titles["web"] || !titles["docs"] {
		t.Fatalf("titles = %v, want api, web, docs", titles)
	}
	if len(e.started) != 3 {
		t.Fatalf("started %v, want all three parts started", e.started)
	}
	st, err := e.run("pA", "status")
	if err != nil || !strings.Contains(st, "3 parts") || !strings.Contains(st, "merger not started") {
		t.Fatalf("status = %q, %v; want the swarm with 3 parts and no merger yet", st, err)
	}
}

func TestSwarmMergerStartsOnlyWhenEveryPartIsDone(t *testing.T) {
	e := newSwarmEnv(t, swarmThreeParts)
	if _, err := e.run("pA", "3", "--review", "pane:p7", "ship", "the", "route"); err != nil {
		t.Fatalf("##swarm: %v", err)
	}
	parts := append([]string(nil), e.started...)
	for i, id := range parts {
		if err := e.task("pA", "done", id); err != nil {
			t.Fatalf("done %s: %v", id, err)
		}
		if i < len(parts)-1 && len(e.board(t)) != 3 {
			t.Fatalf("a merger appeared after %d of %d parts", i+1, len(parts))
		}
	}
	list := e.board(t)
	if len(list) != 4 || len(e.started) != 4 {
		t.Fatalf("after every part: %d tasks, started %v; want the merger added and started", len(list), e.started)
	}
	var merger taskboard.Task
	for _, tk := range list {
		if tk.ID == e.started[3] {
			merger = tk
		}
	}
	for _, want := range []string{"combine the three branches", "git diff --name-only", "##task handoff", "pane:p7", parts[0], parts[2]} {
		if !strings.Contains(merger.Body, want) {
			t.Errorf("merger body lacks %q:\n%s", want, merger.Body)
		}
	}
	if _, err := e.run("pA", "status"); err != nil {
		t.Fatal(err)
	}
	if len(e.board(t)) != 4 || len(e.started) != 4 {
		t.Fatalf("status started a second merger: %d tasks, started %v", len(e.board(t)), e.started)
	}
}

func TestSwarmRefusesBadArgsAndBadSplit(t *testing.T) {
	overlap := `{"parts":[{"id":1,"title":"a","do":"x","done_when":"y","scope":["internal/"]},{"id":2,"title":"b","do":"x","done_when":"y","scope":["internal/api/"]}],"merge":"m"}`
	e := newSwarmEnv(t, overlap, overlap)
	for _, a := range [][]string{{"1", "goal"}, {"9", "goal"}, {"3"}} {
		if _, err := e.run("pA", a...); err == nil {
			t.Errorf("%q accepted", a)
		}
	}
	if _, err := e.run("pA", "2", "goal"); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("overlapping split: %v, want refused naming the overlap", err)
	}
	if n := len(e.board(t)); n != 0 || len(e.started) != 0 {
		t.Fatalf("a refused swarm left %d tasks and started %v", n, e.started)
	}
}
