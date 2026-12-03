// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// G15b: a role's tasks: become cron jobs that prompt the role through the
// humanoid registry, with no pane needed.

const opsSkill = `---
name: ops
description: Operations for Acme Test Ltd
contacts:
  slack:
    bot_token: ${NEVER_EXPANDED_BY_THE_SCHEDULER}
role:
  handoff: [marketing]
  company_events: [enquiry, order]
  tasks:
    - name: triage
      schedule: "0 9 * * 1-5"
      prompt: "Check new enquiries and orders.\nDecide who handles each."
---
You run operations for Acme Test Ltd.
`

const marketingSkill = `---
name: marketing
description: Marketing for Acme Test Ltd
role:
  tasks:
    - name: weekly-update
      schedule: "0 10 * * 1"
      timezone: UTC
      prompt: Draft this week's update for the team channel.
---
You run marketing for Acme Test Ltd.
`

func writeHumanoidSkill(t *testing.T, ryshDir, name, body string) {
	t.Helper()
	dir := filepath.Join(ryshDir, "humanoids", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRoleTaskWorkspace is a scheduler-only workspace whose role prompts are
// collected instead of sent to a registry.
func newRoleTaskWorkspace(t *testing.T) (*WorkspaceActor, *[]*msg.MsgHumanoidPrompt) {
	t.Helper()
	dir := t.TempDir()
	ryshDir := filepath.Join(dir, ".rysh")
	writeHumanoidSkill(t, ryshDir, "ops", opsSkill)
	writeHumanoidSkill(t, ryshDir, "marketing", marketingSkill)
	nc := newABLATestNATS(t)
	var sent []*msg.MsgHumanoidPrompt
	w := &WorkspaceActor{
		cfg:  config.Config{WorkingDirectory: dir, RyshDir: ryshDir},
		pub:  msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry()),
		cron: &cronScheduler{loaded: true},
	}
	w.policy = &policy.Policy{Loaded: true}
	w.roleTaskSend = func(p *msg.MsgHumanoidPrompt) { sent = append(sent, p) }
	return w, &sent
}

func TestRoleTasksSyncIntoCronJobs(t *testing.T) {
	w, _ := newRoleTaskWorkspace(t)
	w.syncRoleTasks()

	ops := w.findCronJob("role-ops-triage")
	mkt := w.findCronJob("role-marketing-weekly-update")
	if ops == nil || mkt == nil {
		t.Fatalf("role jobs = ops %v marketing %v", ops, mkt)
	}
	if ops.Mode != cronModeRole || ops.Target != "ops" || ops.Schedule != "0 9 * * 1-5" || !ops.Enabled {
		t.Errorf("ops job = %+v", ops)
	}
	if ops.Input != "[task triage] Check new enquiries and orders. Decide who handles each." {
		t.Errorf("ops input not one clean line: %q", ops.Input)
	}
	if mkt.Timezone != "UTC" || mkt.Target != "marketing" {
		t.Errorf("marketing job = %+v", mkt)
	}
	if strings.Contains(ops.Input, "NEVER_EXPANDED") {
		t.Error("the scheduler read beyond the role block")
	}

	// A second sync changes nothing; a removed task's job goes.
	w.syncRoleTasks()
	if n := len(w.cron.jobs); n != 2 {
		t.Fatalf("jobs after resync = %d, want 2", n)
	}
	writeHumanoidSkill(t, w.cfg.RyshDir, "marketing", "---\nname: marketing\nrole:\n  handoff: []\n---\nbody\n")
	w.syncRoleTasks()
	if w.findCronJob("role-marketing-weekly-update") != nil {
		t.Error("the job of a removed task is still there")
	}
	if w.findCronJob("role-ops-triage") == nil {
		t.Error("the ops job was removed with marketing's")
	}
	// A hand-made job is never touched by the sync.
	w.cron.jobs = append(w.cron.jobs, &cron.Job{Name: "mine", Schedule: "@daily", Input: "echo hi", Enabled: true})
	w.syncRoleTasks()
	if w.findCronJob("mine") == nil {
		t.Error("the sync removed a job it does not own")
	}
}

func TestRoleTasksSkipBadEntriesAndCapPerRole(t *testing.T) {
	w, _ := newRoleTaskWorkspace(t)
	var b strings.Builder
	b.WriteString("---\nname: ops\nrole:\n  tasks:\n")
	b.WriteString("    - name: bad schedule\n      schedule: \"0 9 * *\"\n      prompt: x\n")
	b.WriteString("    - name: no-prompt\n      schedule: \"@daily\"\n      prompt: \"  \"\n")
	b.WriteString("    - name: \"bad name!\"\n      schedule: \"@daily\"\n      prompt: x\n")
	for i := 0; i < 12; i++ {
		b.WriteString("    - name: t" + string(rune('a'+i)) + "\n      schedule: \"@daily\"\n      prompt: do " + string(rune('a'+i)) + "\n")
	}
	b.WriteString("---\nbody\n")
	writeHumanoidSkill(t, w.cfg.RyshDir, "ops", b.String())
	w.syncRoleTasks()
	n := 0
	for _, j := range w.cron.jobs {
		if strings.HasPrefix(j.Name, "role-ops-") {
			n++
		}
	}
	if n != roleTasksMax {
		t.Errorf("ops jobs = %d, want the cap %d (bad entries skipped)", n, roleTasksMax)
	}
	if w.findCronJob("role-ops-bad schedule") != nil || w.findCronJob("role-ops-no-prompt") != nil {
		t.Error("a bad task became a job")
	}
}

func TestRoleTaskFiresToTheRegistryWithoutAPane(t *testing.T) {
	w, sent := newRoleTaskWorkspace(t)
	now := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC) // a Monday
	w.cronNow = func() time.Time { return now }
	w.cronRestore()
	j := w.findCronJob("role-ops-triage")
	if j == nil {
		t.Fatal("cron restore did not sync the role tasks")
	}
	now = now.Add(time.Hour)
	w.handleCronTick(nil)
	if len(*sent) != 1 || (*sent)[0].HumanoidName != "ops" || !strings.HasPrefix((*sent)[0].Prompt, "[task triage] ") {
		t.Fatalf("prompts = %+v", *sent)
	}
	if len(j.Runs) != 1 || j.Runs[0].Status != cron.StatusOK {
		t.Fatalf("runs = %+v", j.Runs)
	}
}

func TestRoleTaskIsBlockedUnderABlockedPolicy(t *testing.T) {
	w, sent := newRoleTaskWorkspace(t)
	now := time.Date(2026, 11, 16, 8, 59, 0, 0, time.UTC)
	w.cronNow = func() time.Time { return now }
	w.cronRestore()
	w.policy = blockedPolicy()
	now = now.Add(time.Minute)
	w.handleCronTick(nil)
	if len(*sent) != 0 {
		t.Fatalf("a role task fired under a blocked policy: %+v", *sent)
	}
	if j := w.findCronJob("role-ops-triage"); j == nil || len(j.Runs) != 1 || j.Runs[0].Status != cron.StatusBlocked {
		t.Fatalf("run not recorded blocked: %+v", j)
	}
}
