// SPDX-License-Identifier: Apache-2.0

package onboardtpl

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/activation"
)

// ONBOARD-2 (sprint 0.2.30 row E, `rysh onboard` step 4): three embedded
// templates a new user can start from. The list is the activation word list,
// so every start can be counted.
func TestTemplatesAreFixedListOfThree(t *testing.T) {
	var names []string
	for _, tp := range All() {
		names = append(names, tp.Name)
		if tp.Title == "" || len(tp.Panes) == 0 {
			t.Errorf("%s: needs a title and at least one pane: %+v", tp.Name, tp)
		}
		for _, p := range tp.Panes {
			if p.Agent != "claude" || strings.TrimSpace(p.Prompt) == "" {
				t.Errorf("%s: pane %+v, want a claude pane with a starter prompt", tp.Name, p)
			}
		}
		if _, err := activation.TemplateWord(tp.Name); err != nil {
			t.Errorf("%s has no activation word: %v", tp.Name, err)
		}
	}
	if want := activation.TemplateNames(); len(want) != 3 || !slices.Equal(names, want) {
		t.Fatalf("templates %v, want the activation list %v (three)", names, want)
	}
	if tp, err := Get("nightly-report"); err != nil || tp.Schedule == "" {
		t.Errorf("nightly-report: %+v %v, want a schedule", tp, err)
	}
	if _, err := Get("rm -rf"); err == nil {
		t.Error("Get of an unknown name succeeded")
	}
}

type opener struct {
	ops     []string
	prompts []string
	wtErr   error
}

func (o *opener) NewWorktree(_ context.Context, name string) (string, error) {
	o.ops = append(o.ops, "worktree "+name)
	if o.wtErr != nil {
		return "", o.wtErr
	}
	return "/wt/" + name, nil
}

func (o *opener) StartPane(_ context.Context, agent, prompt, dir string) error {
	o.ops = append(o.ops, "pane "+agent+" "+dir)
	o.prompts = append(o.prompts, prompt)
	return nil
}

func (o *opener) AddSchedule(_ context.Context, spec, prompt string) error {
	o.ops = append(o.ops, "schedule "+spec)
	return nil
}

func TestFixBugTemplateOpensWorktreePane(t *testing.T) {
	tp, err := Get("fix-a-bug")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(tp.Panes) != 1 || !tp.Panes[0].Worktree || tp.Schedule != "" {
		t.Fatalf("fix-a-bug = %+v, want one worktree pane and no schedule", tp)
	}
	o := &opener{}
	if err := Open(context.Background(), o, tp); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if want := []string{"worktree fix-a-bug", "pane claude /wt/fix-a-bug"}; !slices.Equal(o.ops, want) {
		t.Fatalf("ops = %v, want %v", o.ops, want)
	}
	if o.prompts[0] != tp.Panes[0].Prompt {
		t.Errorf("pane prompt %q, want the template's", o.prompts[0])
	}
	// No worktree, no pane.
	o = &opener{wtErr: errors.New("not a git repo")}
	if err := Open(context.Background(), o, tp); err == nil || len(o.ops) != 1 {
		t.Fatalf("worktree failure: err %v ops %v", err, o.ops)
	}
}
