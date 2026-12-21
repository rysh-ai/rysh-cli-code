// SPDX-License-Identifier: Apache-2.0

package actors

// Crews (CREW-ID, sprint 0.2.30): a crew is a role humanoid with a scheduled
// task, made by `rysh crew add`. Its schedule is a role task, so the cron
// restore re-syncs it after a restart; ##crew sync picks up a crew added
// while the session runs.

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/memory"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

// RoleTaskJob is one role task as the scheduler runs it. `rysh crew ls` uses
// the same reader, so what it lists is what runs.
type RoleTaskJob struct {
	Name, Role, Schedule, Timezone, Input string
}

// ReadRoleTasks reads the role tasks of every humanoid skill file under
// <ryshDir>/humanoids. Only the frontmatter's name and role block are read:
// nothing is expanded, so the scheduler never resolves a secret. ok is false
// when the directory cannot be read for a reason other than being missing.
func ReadRoleTasks(ryshDir string) (jobs []RoleTaskJob, ok bool) {
	dir := filepath.Join(ryshDir, "humanoids")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, os.IsNotExist(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name(), "SKILL.md"))
		if err != nil {
			continue
		}
		fmRaw, _, found := splitFrontmatter(string(data))
		if !found {
			continue
		}
		var fm struct {
			Name string            `yaml:"name"`
			Role *msg.HumanoidRole `yaml:"role"`
		}
		if yaml.Unmarshal([]byte(fmRaw), &fm) != nil || fm.Role == nil {
			continue
		}
		role := fm.Name
		if role == "" {
			role = e.Name()
		}
		n := 0
		for _, t := range fm.Role.Tasks {
			if n == roleTasksMax {
				slog.Warn("role tasks: over the cap, the rest are not scheduled", "role", role, "max", roleTasksMax)
				break
			}
			name := roleJobPrefix + role + "-" + t.Name
			prompt := tools.CleanLine(t.Prompt, roleTaskPromptMax)
			if prompt == "" {
				slog.Warn("role tasks: task has no prompt", "role", role, "task", t.Name)
				continue
			}
			input := "[task " + t.Name + "] " + prompt
			if err := cron.Validate(name, t.Schedule, t.Timezone, input); err != nil {
				slog.Warn("role tasks: task not scheduled", "role", role, "task", t.Name, "err", err)
				continue
			}
			jobs = append(jobs, RoleTaskJob{Name: name, Role: role, Schedule: t.Schedule, Timezone: t.Timezone, Input: input})
			n++
		}
	}
	return jobs, true
}

// handleCrewCommand runs `##crew sync [name]`: re-sync every role task now
// (as a cron restore does) and, with a name, load that crew's humanoid.
func (w *WorkspaceActor) handleCrewCommand(out *strings.Builder, paneID string, args []string) {
	if len(args) == 0 || args[0] != "sync" || len(args) > 2 {
		ryshWriter(out).UsageLineIn("crew", "##crew sync [name]")
		w.failRyshUsage("usage: %s", "##crew sync [name]")
		return
	}
	if w.cron == nil {
		fmt.Fprintf(out, "\n[crew] the scheduler is not running in this session\n")
		w.failRysh("crew sync: no scheduler")
		return
	}
	w.syncRoleTasks()
	jobs, _ := w.readRoleTasks()
	fmt.Fprintf(out, "\n[crew] role tasks synced (%d scheduled)\n", len(jobs))
	for _, rt := range jobs {
		if j := w.findCronJob(rt.name); j != nil && j.Mode == cronModeRole {
			fmt.Fprintf(out, "  %-28s %-14s next %s\n", rt.name, rt.role, j.NextRun.Format("2006-01-02 15:04 MST"))
		}
	}
	if len(args) == 2 {
		name := args[1]
		if !memory.ValidRoleName(name) {
			fmt.Fprintf(out, "[crew] %q is not a crew name\n", name)
			w.failRysh("crew sync: bad name %q", name)
			return
		}
		if w.humanoidLoaded(name) {
			fmt.Fprintf(out, "[crew] %s is already running\n", name)
			return
		}
		w.createHumanoidFromFile(out, paneID, name)
	}
}
