// SPDX-License-Identifier: Apache-2.0

// Package onboardtpl holds the onboarding templates `rysh onboard` offers as
// its fourth step (ONBOARD-2, sprint 0.2.30 row E). They are embedded JSON
// files, one per activation.TemplateNames() entry, so every start maps to one
// fixed activation word.
package onboardtpl

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"

	"github.com/rysh-ai/rysh-cli-code/internal/activation"
)

//go:embed templates/*.json
var files embed.FS

// Pane is one pane a template opens.
type Pane struct {
	Agent    string `json:"agent"`
	Prompt   string `json:"prompt"`
	Worktree bool   `json:"worktree"`
}

// Template is one embedded onboarding template.
type Template struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Panes    []Pane `json:"panes"`
	Schedule string `json:"schedule,omitempty"`
}

// Opener does what a template asks: worktrees, panes, schedules.
type Opener interface {
	NewWorktree(ctx context.Context, name string) (string, error)
	StartPane(ctx context.Context, agent, prompt, dir string) error
	AddSchedule(ctx context.Context, spec, prompt string) error
}

// All returns the templates in menu order. An embedded file that does not
// parse is a build mistake the tests catch, so it panics.
func All() []Template {
	var out []Template
	for _, name := range activation.TemplateNames() {
		t, err := load(name)
		if err != nil {
			panic(err)
		}
		out = append(out, t)
	}
	return out
}

// Get returns the template called name; only the fixed names exist.
func Get(name string) (Template, error) {
	if _, err := activation.TemplateWord(name); err != nil {
		return Template{}, fmt.Errorf("onboardtpl: no template %q", name)
	}
	return load(name)
}

func load(name string) (Template, error) {
	raw, err := files.ReadFile("templates/" + name + ".json")
	if err != nil {
		return Template{}, fmt.Errorf("onboardtpl: %s: %w", name, err)
	}
	var t Template
	if err := json.Unmarshal(raw, &t); err != nil || t.Name != name {
		return Template{}, fmt.Errorf("onboardtpl: %s: bad template file (%v)", name, err)
	}
	return t, nil
}

// Open starts what t asks for through o: each pane (in a new worktree when it
// says so), then its schedule. The first failure stops it.
func Open(ctx context.Context, o Opener, t Template) error {
	for _, p := range t.Panes {
		dir := ""
		if p.Worktree {
			d, err := o.NewWorktree(ctx, t.Name)
			if err != nil {
				return fmt.Errorf("onboardtpl: %s: worktree: %w", t.Name, err)
			}
			dir = d
		}
		if err := o.StartPane(ctx, p.Agent, p.Prompt, dir); err != nil {
			return fmt.Errorf("onboardtpl: %s: pane: %w", t.Name, err)
		}
	}
	if t.Schedule != "" && len(t.Panes) > 0 {
		if err := o.AddSchedule(ctx, t.Schedule, t.Panes[0].Prompt); err != nil {
			return fmt.Errorf("onboardtpl: %s: schedule: %w", t.Name, err)
		}
	}
	return nil
}
