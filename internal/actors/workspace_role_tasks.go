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
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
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

// readRoleTasks reads the role tasks of the session's humanoid skill files.
func (w *WorkspaceActor) readRoleTasks() (jobs []roleTaskJob, ok bool) {
	ryshDir := w.cfg.RyshDir
	if ryshDir == "" {
		ryshDir = filepath.Join(w.cfg.WorkingDirectory, ".rysh")
	}
	all, ok := ReadRoleTasks(ryshDir)
	for _, j := range all {
		jobs = append(jobs, roleTaskJob{name: j.Name, role: j.Role, schedule: j.Schedule, tz: j.Timezone, input: j.Input})
	}
	return jobs, ok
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
