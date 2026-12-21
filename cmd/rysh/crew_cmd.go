// SPDX-License-Identifier: Apache-2.0

package main

// rysh crew (CREW-ID, sprint 0.2.30; design out/crew-id/design.md): a crew is
// a role humanoid with a scheduled task, made in one line. It is not a second
// agent kind: the skill file is the one `rysh assistant` writes (channel block,
// owner-only allowlist, secrets as ${ENV}), plus a role.tasks entry. The
// workspace cron syncs role tasks at every restore, so a crew survives a
// daemon restart; its memory is the role store <rysh dir>/memory/roles/<name>,
// injected into its own prompt only.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/rysh-ai/rysh-cli-code/internal/actors"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/memory"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
)

// crewNow is the clock `rysh crew ls` computes next runs from; a test pins it.
var crewNow = time.Now

// crewPromptFileMax caps --prompt-file (the role task prompt cap is 2000).
const crewPromptFileMax = 16 << 10

const crewUsage = `usage:
  rysh crew add <name> --channel <preset> --owner <id> [--<cred>-env NAME ...]
                --every "<cron>" [--tz <zone>] (--prompt <text> | --prompt-file <f>)
                [--task <task>] [--agent <provider>]
  rysh crew ls
  rysh crew rm <name> [--forget]`

// runCrew implements `rysh crew add|ls|rm`.
func runCrew(cfg config.Config, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(progname.Rewrite(crewUsage))
	}
	switch args[0] {
	case "add":
		return crewAdd(args[1:], out)
	case "ls", "list":
		return crewList(out)
	case "rm", "remove":
		return crewRemove(args[1:], out)
	default:
		return fmt.Errorf("unknown crew command %q\n%s", args[0], progname.Rewrite(crewUsage))
	}
}

func crewAdd(args []string, out io.Writer) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New(progname.Rewrite(crewUsage))
	}
	name := args[0]
	if !memory.ValidRoleName(name) {
		return fmt.Errorf("crew name %q: want lower-case letters, digits, - or _ (at most 40)", name)
	}
	if skillFileExists(name) {
		return fmt.Errorf("%s already exists: pick another name, or rysh crew rm %s first", skillFilePath(name), name)
	}
	if f := repeatedFlag(args[1:]); f != "" {
		return fmt.Errorf("%s is given twice: give it once", f)
	}
	task := strings.TrimSpace(flagVal(args, "--task"))
	if task == "" {
		task = "main"
	}
	if !memory.ValidRoleName(task) {
		return fmt.Errorf("task name %q: want lower-case letters, digits, - or _", task)
	}
	every := strings.TrimSpace(flagVal(args, "--every"))
	if every == "" {
		return errors.New(`--every "<cron>" is required (e.g. "0 9 * * 1-5" or @daily)`)
	}
	tz := strings.TrimSpace(flagVal(args, "--tz"))
	prompt, err := crewPrompt(args)
	if err != nil {
		return err
	}
	// The scheduler's own checks, so add never writes a task it would drop.
	if err := cron.Validate("role-"+name+"-"+task, every, tz, "[task "+task+"] "+prompt); err != nil {
		return err
	}

	preset, err := pickPresetFrom(nil, "", args, nil, false)
	if err != nil {
		return err
	}
	owner := strings.TrimSpace(flagVal(args, "--owner"))
	if owner == "" {
		return errors.New("--owner <id> is required: the crew's allowlist is seeded with the owner only")
	}
	fields, values, err := collectAssistantCreds(preset.Channel, args, bufio.NewReader(strings.NewReader("")), false)
	if err != nil {
		return err
	}
	for i, f := range fields {
		if f.EnvName != "" && !strings.HasPrefix(strings.TrimSpace(values[i]), "${") {
			return fmt.Errorf("%s must be given as --%s-env <NAME>", f.Label, strings.ReplaceAll(f.Key, "_", "-"))
		}
	}

	content, err := buildSkillMarkdown(skillSpec{
		Name:        name,
		Description: "crew " + name,
		Provider:    strings.TrimSpace(flagVal(args, "--agent")),
		Channel:     preset.Channel,
		Fields:      fields,
		Values:      values,
		Allowlist:   []string{owner},
		Role:        &msg.HumanoidRole{Tasks: []msg.RoleTask{{Name: task, Schedule: every, Timezone: tz, Prompt: prompt}}},
		Body:        fmt.Sprintf("You are %s, a crew member of this project. Do the task you are given and post the result to your channel. Keep it short.", name),
	})
	if err != nil {
		return err
	}
	path, err := writeSkillFile(name, content, false)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "crew %s written: %s\n", name, path)
	fmt.Fprintf(out, "  task %s runs %q%s on %s\n", task, every, tzNote(tz), preset.Channel)
	fmt.Fprintf(out, "  governance: human — each post is a draft the owner approves (edit governance in the file to change it)\n")
	fmt.Fprintf(out, "  a running session picks it up with: ##crew sync %s (a new session does by itself)\n", name)
	return nil
}

// repeatedFlag returns the first --flag that args give twice, or "". Every
// crew add flag takes a value, so a value is skipped and never counted, even
// one that starts with --. flagVal reads only the first of a pair, so a second
// one would otherwise be dropped without a word (CREW-ID, batch 3 ea0f362b).
func repeatedFlag(args []string) string {
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			continue
		}
		if seen[a] {
			return a
		}
		seen[a] = true
		i++ // its value
	}
	return ""
}

func crewPrompt(args []string) (string, error) {
	prompt := flagVal(args, "--prompt")
	if f := flagVal(args, "--prompt-file"); f != "" {
		if prompt != "" {
			return "", errors.New("give --prompt or --prompt-file, not both")
		}
		fh, err := os.Open(f)
		if err != nil {
			return "", fmt.Errorf("--prompt-file: %w", err)
		}
		defer fh.Close()
		b, err := io.ReadAll(io.LimitReader(fh, crewPromptFileMax+1))
		if err != nil {
			return "", fmt.Errorf("--prompt-file: %w", err)
		}
		if len(b) > crewPromptFileMax {
			return "", fmt.Errorf("--prompt-file is over %d bytes", crewPromptFileMax)
		}
		prompt = string(b)
	}
	if prompt = strings.TrimSpace(prompt); prompt == "" {
		return "", errors.New("--prompt <text> or --prompt-file <f> is required")
	}
	return prompt, nil
}

func tzNote(tz string) string {
	if tz == "" {
		return ""
	}
	return " (" + tz + ")"
}

// crewFacts reads what ls and rm need from a skill file: its channels and
// whether it has a role block (a humanoid without one is not a crew).
func crewFacts(name string) (channels []string, isCrew bool) {
	raw, err := os.ReadFile(skillFilePath(name))
	if err != nil {
		return nil, false
	}
	fmRaw, _, ok := splitSkillFrontmatter(string(raw))
	if !ok {
		return nil, false
	}
	var fm struct {
		Contacts map[string]yaml.Node `yaml:"contacts"`
		Role     *msg.HumanoidRole    `yaml:"role"`
	}
	if yaml.Unmarshal([]byte(fmRaw), &fm) != nil || fm.Role == nil {
		return nil, false
	}
	for c := range fm.Contacts {
		channels = append(channels, c)
	}
	return channels, true
}

func crewList(out io.Writer) error {
	entries, err := os.ReadDir(filepath.Join(".rysh", "humanoids"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	jobs, _ := actors.ReadRoleTasks(".rysh")
	byRole := map[string][]actors.RoleTaskJob{}
	for _, j := range jobs {
		byRole[j.Role] = append(byRole[j.Role], j)
	}
	now := crewNow()
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		chans, isCrew := crewFacts(e.Name())
		if !isCrew {
			continue
		}
		n++
		ch := strings.Join(chans, ",")
		if ch == "" {
			ch = "-"
		}
		tasks := byRole[e.Name()]
		if len(tasks) == 0 {
			fmt.Fprintf(out, "%-20s %-9s %-12s\n", e.Name(), "no-tasks", ch)
			continue
		}
		for _, t := range tasks {
			j := cron.Job{Schedule: t.Schedule, Timezone: t.Timezone}
			next := "?"
			if j.ComputeNext(now) == nil {
				next = j.NextRun.Format("2006-01-02T15:04Z07:00")
			}
			fmt.Fprintf(out, "%-20s %-9s %-12s %s next=%s\n", e.Name(), "active", ch, t.Name, next)
		}
	}
	if n == 0 {
		fmt.Fprintln(out, "no crews (rysh crew add <name> ... makes one)")
	}
	return nil
}

func crewRemove(args []string, out io.Writer) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New(progname.Rewrite(crewUsage))
	}
	name := args[0]
	if !memory.ValidRoleName(name) {
		return fmt.Errorf("crew name %q: want lower-case letters, digits, - or _", name)
	}
	if _, isCrew := crewFacts(name); !isCrew {
		return fmt.Errorf("%s is not a crew (no skill file with a role block)", name)
	}
	if err := os.RemoveAll(filepath.Dir(skillFilePath(name))); err != nil {
		return err
	}
	fmt.Fprintf(out, "crew %s removed (a running session drops its schedule at ##crew sync or the next start)\n", name)
	mem := filepath.Join(".rysh", memory.DirName, memory.RolesDir, name)
	if hasFlag(args, "--forget") {
		if err := os.RemoveAll(mem); err != nil {
			return err
		}
		fmt.Fprintf(out, "  its memory %s is removed\n", mem)
	} else if _, err := os.Stat(mem); err == nil {
		fmt.Fprintf(out, "  its memory %s is kept (--forget removes it)\n", mem)
	}
	return nil
}
