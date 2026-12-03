// SPDX-License-Identifier: Apache-2.0

package actors

// Role tasks (G15b, design note out/channels-g15b-design.md).
//
// A role's skill file may list recurring tasks under role.tasks. Each becomes
// a cron job named role-<role>-<task> (mode "role"), synced at cron restore the
// way recipe schedules are. A role job is not routed through a pane: it is
// sent to the humanoid registry as a prompt to the role, so it runs while the
// session is detached or has no pane, and the registry's policy gate applies.

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

const (
	// cronModeRole marks a job that prompts a role agent (G15b).
	cronModeRole = "role"
	// roleTasksMax caps the tasks synced for one role.
	roleTasksMax = 10
	// roleTaskPromptMax caps a task's prompt (the hand-off cap).
	roleTaskPromptMax = 2000
	// roleJobPrefix starts every role task job's name.
	roleJobPrefix = "role-"
)

// roleTaskJob is one task as a cron job.
type roleTaskJob struct {
	name, role, schedule, tz, input string
}

// readRoleTasks reads the role tasks of every humanoid skill file under
// <rysh dir>/humanoids. Only the frontmatter's name and role block are read:
// nothing is expanded, so the scheduler never resolves a secret.
func (w *WorkspaceActor) readRoleTasks() (jobs []roleTaskJob, ok bool) {
	ryshDir := w.cfg.RyshDir
	if ryshDir == "" {
		ryshDir = filepath.Join(w.cfg.WorkingDirectory, ".rysh")
	}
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
			jobs = append(jobs, roleTaskJob{name: name, role: role, schedule: t.Schedule, tz: t.Timezone, input: input})
			n++
		}
	}
	return jobs, true
}

// syncRoleTasks upserts a job per role task and removes the role jobs whose
// task is gone. Jobs it does not own (any other name or mode) are untouched.
// When the humanoids directory cannot be read (other than missing), nothing is
// removed.
func (w *WorkspaceActor) syncRoleTasks() {
	if w.cron == nil {
		return
	}
	want, ok := w.readRoleTasks()
	if !ok {
		return
	}
	now := w.cronClock()
	keep := map[string]bool{}
	changed := false
	for _, rt := range want {
		keep[rt.name] = true
		if j := w.findCronJob(rt.name); j != nil {
			if j.Mode != cronModeRole {
				continue // a hand-made job with the same name: leave it
			}
			if j.Schedule != rt.schedule || j.Timezone != rt.tz || j.Input != rt.input || j.Target != rt.role {
				j.Schedule, j.Timezone, j.Input, j.Target = rt.schedule, rt.tz, rt.input, rt.role
				_ = j.ComputeNext(now)
				changed = true
			}
			continue
		}
		if len(w.cron.jobs) >= cron.MaxJobs {
			continue
		}
		j := &cron.Job{ID: uuid.New().String(), Name: rt.name, Schedule: rt.schedule, Timezone: rt.tz,
			Target: rt.role, Mode: cronModeRole, Input: rt.input, Enabled: true}
		_ = j.ComputeNext(now)
		w.cron.jobs = append(w.cron.jobs, j)
		changed = true
	}
	kept := w.cron.jobs[:0]
	for _, j := range w.cron.jobs {
		if j.Mode == cronModeRole && strings.HasPrefix(j.Name, roleJobPrefix) && !keep[j.Name] {
			changed = true
			continue
		}
		kept = append(kept, j)
	}
	w.cron.jobs = kept
	if changed {
		w.cronPersist()
	}
}

// fireRoleTask sends a role job's prompt to the role through the humanoid
// registry. A blocked (unparseable) policy refuses it, as it refuses every
// governed cron prompt.
func (w *WorkspaceActor) fireRoleTask(j *cron.Job) {
	at := w.cronClock()
	if w.policyBlocked() {
		if w.activePaneID != "" && w.pub != nil {
			w.notifyPolicyBlocked(w.activePaneID)
		}
		j.RecordRun(cron.Run{At: at, Status: cron.StatusBlocked, Note: "refused: policy failed to load (fail-closed)"})
		return
	}
	p := &msg.MsgHumanoidPrompt{HumanoidName: j.Target, Prompt: j.Input}
	switch {
	case w.roleTaskSend != nil:
		w.roleTaskSend(p)
	case w.humanoidRegistryPID != nil && w.actorSystem != nil:
		w.actorSystem.Root.Send(w.humanoidRegistryPID, p)
	default:
		j.RecordRun(cron.Run{At: at, Status: cron.StatusError, Note: "humanoid registry not available"})
		return
	}
	if w.activePaneID != "" && w.pub != nil {
		_ = w.pub.SendPaneRyshOutput(w.activePaneID, fmt.Sprintf("\n[cron] fired %q → @%s\n", j.Name, j.Target))
	}
	j.RecordRun(cron.Run{At: at, Status: cron.StatusOK, Note: "sent to @" + j.Target + " at " + at.Format(time.RFC3339)})
}
