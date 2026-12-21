// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/rysh-ai/rysh-cli-code/internal/actors"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CREW-ID (sprint 0.2.30 phase B, design note out/crew-id/design.md on root
// cli-core-records 1e3c220d): a crew is a role humanoid with a scheduled task,
// made in one line. The schedule is the role task the workspace cron already
// syncs at every restore, so a crew survives a daemon restart by the same path.

func crewAddArgs(name string, extra ...string) []string {
	return append([]string{"add", name,
		"--channel", "telegram", "--owner", "424242", "--bot-token-env", "TG_TOKEN",
		"--every", "0 9 * * 1-5", "--tz", "UTC", "--prompt", "Post the standup summary to the team."}, extra...)
}

type crewFrontmatter struct {
	Name     string                       `yaml:"name"`
	Provider string                       `yaml:"provider"`
	Contacts map[string]msg.ChannelConfig `yaml:"contacts"`
	Role     *msg.HumanoidRole            `yaml:"role"`
}

func parseCrewSkill(t *testing.T, name string) crewFrontmatter {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(".rysh", "humanoids", name, "SKILL.md"))
	if err != nil {
		t.Fatalf("crew skill not written: %v", err)
	}
	fmRaw, _, ok := splitSkillFrontmatter(string(raw))
	if !ok {
		t.Fatalf("no frontmatter:\n%s", raw)
	}
	var fm crewFrontmatter
	if err := yaml.Unmarshal([]byte(fmRaw), &fm); err != nil {
		t.Fatalf("frontmatter does not parse: %v\n%s", err, fmRaw)
	}
	return fm
}

func TestCrewAddWritesRoleSkillWithTask(t *testing.T) {
	chdirTemp(t)
	var out strings.Builder
	if err := runCrew(config.Load(), crewAddArgs("standup", "--agent", "anthropic"), &out); err != nil {
		t.Fatalf("crew add: %v", err)
	}
	fm := parseCrewSkill(t, "standup")
	if fm.Name != "standup" || fm.Provider != "anthropic" {
		t.Errorf("name %q provider %q", fm.Name, fm.Provider)
	}
	cc := fm.Contacts["telegram"]
	if cc.BotToken != "${TG_TOKEN}" || len(cc.Allowlist) != 1 || cc.Allowlist[0] != "424242" {
		t.Errorf("telegram block: bot_token %q allowlist %v", cc.BotToken, cc.Allowlist)
	}
	if fm.Role == nil || len(fm.Role.Tasks) != 1 {
		t.Fatalf("role block: %+v", fm.Role)
	}
	task := fm.Role.Tasks[0]
	if task.Name != "main" || task.Schedule != "0 9 * * 1-5" || task.Timezone != "UTC" || task.Prompt != "Post the standup summary to the team." {
		t.Errorf("task: %+v", task)
	}
	// The scheduler's own reader yields the job: what add writes is what runs,
	// and what every cron restore re-syncs (restart survival).
	jobs, ok := actors.ReadRoleTasks(".rysh")
	if !ok || len(jobs) != 1 || jobs[0].Name != "role-standup-main" || jobs[0].Role != "standup" || jobs[0].Schedule != "0 9 * * 1-5" {
		t.Fatalf("ReadRoleTasks: ok %v jobs %+v", ok, jobs)
	}
	if !strings.Contains(out.String(), "##crew sync standup") {
		t.Errorf("add does not tell a running session how to pick it up:\n%s", out.String())
	}
}

func TestCrewAddTaskNameAndPromptFile(t *testing.T) {
	chdirTemp(t)
	if err := os.WriteFile("brief.txt", []byte("Read the open PRs.\nPost a digest.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"add", "pr-digest", "--channel", "telegram", "--owner", "424242", "--bot-token-env", "TG_TOKEN",
		"--every", "@daily", "--task", "digest", "--prompt-file", "brief.txt"}
	var out strings.Builder
	if err := runCrew(config.Load(), args, &out); err != nil {
		t.Fatalf("crew add: %v", err)
	}
	fm := parseCrewSkill(t, "pr-digest")
	if fm.Role == nil || len(fm.Role.Tasks) != 1 || fm.Role.Tasks[0].Name != "digest" ||
		!strings.Contains(fm.Role.Tasks[0].Prompt, "Post a digest.") {
		t.Fatalf("role: %+v", fm.Role)
	}
	jobs, _ := actors.ReadRoleTasks(".rysh")
	if len(jobs) != 1 || jobs[0].Name != "role-pr-digest-digest" {
		t.Fatalf("jobs: %+v", jobs)
	}
}

func TestCrewAddRefusesExistingAndBadTask(t *testing.T) {
	chdirTemp(t)
	if err := runCrew(config.Load(), crewAddArgs("standup"), &strings.Builder{}); err != nil {
		t.Fatalf("first add: %v", err)
	}
	before, _ := os.ReadFile(filepath.Join(".rysh", "humanoids", "standup", "SKILL.md"))
	if err := runCrew(config.Load(), crewAddArgs("standup", "--prompt", "something else"), &strings.Builder{}); err == nil {
		t.Error("an existing crew was accepted")
	}
	after, _ := os.ReadFile(filepath.Join(".rysh", "humanoids", "standup", "SKILL.md"))
	if string(before) != string(after) {
		t.Error("an existing crew's skill file was overwritten")
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"bad name", crewAddArgs("Bad Name")},
		{"path name", crewAddArgs("../escape")},
		{"bad schedule", []string{"add", "c1", "--channel", "telegram", "--owner", "1", "--bot-token-env", "TG_TOKEN", "--every", "every day", "--prompt", "x"}},
		{"no schedule", []string{"add", "c2", "--channel", "telegram", "--owner", "1", "--bot-token-env", "TG_TOKEN", "--prompt", "x"}},
		{"empty prompt", []string{"add", "c3", "--channel", "telegram", "--owner", "1", "--bot-token-env", "TG_TOKEN", "--every", "@daily", "--prompt", "  "}},
		{"missing prompt file", []string{"add", "c4", "--channel", "telegram", "--owner", "1", "--bot-token-env", "TG_TOKEN", "--every", "@daily", "--prompt-file", "nope.txt"}},
		{"bad task name", crewAddArgs("c5", "--task", "Bad Task")},
		{"no owner", []string{"add", "c6", "--channel", "telegram", "--bot-token-env", "TG_TOKEN", "--every", "@daily", "--prompt", "x"}},
		// One --tz only: crewAddArgs already sets --tz UTC, and a second one
		// used to be read as the first (batch 3 ea0f362b).
		{"bad tz", []string{"add", "c7", "--channel", "telegram", "--owner", "1", "--bot-token-env", "TG_TOKEN", "--every", "@daily", "--tz", "Mars/Olympus", "--prompt", "x"}},
		// A flag given twice is refused, never silently read as its first value.
		{"repeated tz", crewAddArgs("c8", "--tz", "Mars/Olympus")},
		{"repeated owner", crewAddArgs("c9", "--owner", "999")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := runCrew(config.Load(), tc.args, &strings.Builder{}); err == nil {
				t.Fatal("accepted")
			}
			entries, _ := os.ReadDir(filepath.Join(".rysh", "humanoids"))
			if len(entries) != 1 {
				var names []string
				for _, e := range entries {
					names = append(names, e.Name())
				}
				t.Fatalf("a refused add left files: %v", names)
			}
		})
	}
}

func TestCrewAddRefusesASecretAsAFlagValue(t *testing.T) {
	chdirTemp(t)
	args := []string{"add", "c1", "--channel", "telegram", "--owner", "1", "--bot-token", "123:not-a-real-token",
		"--every", "@daily", "--prompt", "x"}
	if err := runCrew(config.Load(), args, &strings.Builder{}); err == nil {
		t.Fatal("a secret in argv was accepted")
	}
}

func TestCrewLsShowsNextRun(t *testing.T) {
	chdirTemp(t)
	if err := runCrew(config.Load(), crewAddArgs("standup"), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	// A humanoid with no role block is not a crew.
	if err := os.MkdirAll(filepath.Join(".rysh", "humanoids", "assistant"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(".rysh", "humanoids", "assistant", "SKILL.md"), []byte("---\nname: assistant\n---\nhi\n"), 0o644)

	old := crewNow
	crewNow = func() time.Time { return time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC) } // a Saturday
	t.Cleanup(func() { crewNow = old })

	var out strings.Builder
	if err := runCrew(config.Load(), []string{"ls"}, &out); err != nil {
		t.Fatalf("crew ls: %v", err)
	}
	text := out.String()
	if !strings.Contains(text, "standup") || !strings.Contains(text, "telegram") ||
		!strings.Contains(text, "next=2026-12-07T09:00") {
		t.Errorf("ls lacks the crew, its channel or its next run (Mon 09:00 UTC):\n%s", text)
	}
	if strings.Contains(text, "assistant") {
		t.Errorf("a humanoid with no role is listed as a crew:\n%s", text)
	}
}

func TestCrewRmKeepsMemoryUnlessForget(t *testing.T) {
	chdirTemp(t)
	for _, n := range []string{"a1", "b1"} {
		if err := runCrew(config.Load(), crewAddArgs(n), &strings.Builder{}); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(".rysh", "memory", "roles", n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := runCrew(config.Load(), []string{"rm", "a1"}, &strings.Builder{}); err != nil {
		t.Fatalf("rm: %v", err)
	}
	if _, err := os.Stat(filepath.Join(".rysh", "humanoids", "a1")); !os.IsNotExist(err) {
		t.Error("rm left the crew's skill dir")
	}
	if _, err := os.Stat(filepath.Join(".rysh", "memory", "roles", "a1")); err != nil {
		t.Error("rm without --forget removed the crew's memory")
	}
	if err := runCrew(config.Load(), []string{"rm", "b1", "--forget"}, &strings.Builder{}); err != nil {
		t.Fatalf("rm --forget: %v", err)
	}
	if _, err := os.Stat(filepath.Join(".rysh", "memory", "roles", "b1")); !os.IsNotExist(err) {
		t.Error("rm --forget kept the crew's memory")
	}
	// rm only removes crews: not a plain humanoid, not a path.
	_ = os.MkdirAll(filepath.Join(".rysh", "humanoids", "assistant"), 0o755)
	_ = os.WriteFile(filepath.Join(".rysh", "humanoids", "assistant", "SKILL.md"), []byte("---\nname: assistant\n---\nhi\n"), 0o644)
	for _, bad := range []string{"assistant", "../humanoids", "nope"} {
		if err := runCrew(config.Load(), []string{"rm", bad}, &strings.Builder{}); err == nil {
			t.Errorf("rm %q: accepted", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(".rysh", "humanoids", "assistant", "SKILL.md")); err != nil {
		t.Error("rm removed a humanoid that is not a crew")
	}
}
