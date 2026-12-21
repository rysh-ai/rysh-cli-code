// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
)

// CREW-ID: role tasks sync only at cron start, so a crew added while a
// session runs is picked up by ##crew sync, not only by the next restart.

const standupCrewSkill = `---
name: standup
contacts:
  telegram:
    bot_token: ${NEVER_EXPANDED_BY_THE_SCHEDULER}
role:
  tasks:
    - name: main
      schedule: "0 9 * * 1-5"
      timezone: UTC
      prompt: Post the standup summary to the team.
---
You are standup.
`

func TestCrewSyncSchedulesANewCrewInARunningSession(t *testing.T) {
	w, _ := newRoleTaskWorkspace(t)
	w.syncRoleTasks() // the cron start of a running session
	if w.findCronJob("role-standup-main") != nil {
		t.Fatal("the crew is scheduled before it exists")
	}
	writeHumanoidSkill(t, w.cfg.RyshDir, "standup", standupCrewSkill)

	var out strings.Builder
	w.handleCrewCommand(&out, "p1", []string{"sync"})
	j := w.findCronJob("role-standup-main")
	if j == nil || j.Mode != cronModeRole || j.Target != "standup" || !j.Enabled || j.NextRun.IsZero() {
		t.Fatalf("##crew sync did not schedule the crew: %+v\n%s", j, out.String())
	}
	if w.findCronJob("role-ops-triage") == nil {
		t.Error("##crew sync dropped another role's job")
	}
	if !strings.Contains(out.String(), "standup") {
		t.Errorf("##crew sync does not name what it scheduled:\n%s", out.String())
	}
}

func TestReadRoleTasksIsTheSchedulersReader(t *testing.T) {
	w, _ := newRoleTaskWorkspace(t)
	writeHumanoidSkill(t, w.cfg.RyshDir, "standup", standupCrewSkill)
	jobs, ok := ReadRoleTasks(w.cfg.RyshDir)
	if !ok {
		t.Fatal("ReadRoleTasks: not ok")
	}
	got := map[string]RoleTaskJob{}
	for _, j := range jobs {
		got[j.Name] = j
	}
	s, found := got["role-standup-main"]
	if len(jobs) != 3 || !found || s.Role != "standup" || s.Timezone != "UTC" ||
		s.Input != "[task main] Post the standup summary to the team." {
		t.Fatalf("jobs: %+v", jobs)
	}
	for _, j := range jobs {
		if strings.Contains(j.Input, "NEVER_EXPANDED") {
			t.Error("the reader read beyond the role block")
		}
	}
}
