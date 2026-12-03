// SPDX-License-Identifier: Apache-2.0

package main

// skills_cmd.go — row SK (rr-order-206): the rysh skills the client bundles
// (rysh-ai/rysh-skills at internal/skillsbundle's PIN), made available to the
// agents a user runs. internal/skills holds the rules; this file is the
// `rysh skills` command and the daemon's first-run step.

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/skills"
)

// skillsOptOutEnv turns the automatic install off (as `[rysh]
// skills_install: false` does).
const skillsOptOutEnv = "RYSH_NO_SKILLS"

const skillsUsage = `usage: rysh skills <status|install|update|remove> [--force] [name...]
  status            each bundled skill in ~/.claude/skills and the Codex skills dir
  install [name..]  install or refresh (creates ~/.claude or the Codex dir if missing)
  update  [name..]  refresh where the agent's dir already exists
  remove  [name..]  remove the skills rysh installed (marked .rysh-managed)
  --force           also replace or remove a rysh-installed skill you edited
                    (a skill dir rysh did not install is never touched)
automatic install on first run and after an upgrade: [rysh] skills_install: false
or RYSH_NO_SKILLS=1 turns it off`

func skillsOptedOut(cfg config.Config) bool {
	return !cfg.SkillsInstall || os.Getenv(skillsOptOutEnv) == "1"
}

func skillsTargets() ([]skills.Target, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return skills.DefaultTargets(home, os.Getenv("CODEX_HOME"))
}

// pick keeps the named skills of b (all of them when names is empty).
func pickSkills(b *skills.Bundle, names []string) (*skills.Bundle, error) {
	if len(names) == 0 {
		return b, nil
	}
	out := &skills.Bundle{Commit: b.Commit}
	for _, n := range names {
		found := false
		for _, s := range b.Skills {
			if s.Name == n {
				out.Skills = append(out.Skills, s)
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("rysh skills: %q is not a bundled skill", n)
		}
	}
	return out, nil
}

func printSkillResults(w io.Writer, rs []skills.Result) {
	for _, r := range rs {
		line := fmt.Sprintf("  %-7s %-17s %s", r.Target, r.Skill, r.State)
		if r.Detail != "" {
			line += " (" + r.Detail + ")"
		}
		fmt.Fprintln(w, line)
	}
}

// runSkillsCmd is `rysh skills …` (args[0] == "skills").
func runSkillsCmd(cfg config.Config, args []string, w io.Writer) error {
	if len(args) < 2 {
		return errors.New(skillsUsage)
	}
	verb := args[1]
	force := false
	var names []string
	for _, a := range args[2:] {
		switch {
		case a == "--force":
			force = true
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("rysh skills: unknown flag %s\n%s", a, skillsUsage)
		default:
			names = append(names, a)
		}
	}
	b, err := skills.Embedded()
	if err != nil {
		return err
	}
	ts, err := skillsTargets()
	if err != nil {
		return err
	}
	switch verb {
	case "status":
		fmt.Fprintf(w, "bundled rysh skills: rysh-skills %s (%d skills)\n", b.Commit[:12], len(b.Skills))
		auto := "on"
		if skillsOptedOut(cfg) {
			auto = "off ([rysh] skills_install: false or " + skillsOptOutEnv + "=1)"
		}
		fmt.Fprintf(w, "automatic install: %s\n", auto)
		printSkillResults(w, skills.Status(b, ts))
		return nil
	case "install", "update":
		pb, err := pickSkills(b, names)
		if err != nil {
			return err
		}
		rs := skills.Install(pb, ts, skills.Options{Force: force, CreateRoots: verb == "install", RyshVersion: version})
		printSkillResults(w, rs)
		return resultsError(rs)
	case "remove":
		rs := skills.Remove(ts, names, force)
		if len(rs) == 0 {
			fmt.Fprintln(w, "  nothing to remove")
		}
		printSkillResults(w, rs)
		return resultsError(rs)
	}
	return fmt.Errorf("rysh skills: unknown verb %q\n%s", verb, skillsUsage)
}

func resultsError(rs []skills.Result) error {
	for _, r := range rs {
		if r.State == skills.StateUnsupported {
			return skills.ErrUnsupported
		}
	}
	for _, r := range rs {
		if r.State == skills.StateError {
			return errors.New("rysh skills: some skills could not be written (see above)")
		}
	}
	return nil
}

// autoInstallSkills is the daemon's first-run / after-upgrade step: the opt-out
// is checked before anything is written; then the bundled skills go into the
// agent dirs that exist, and RYSH_SKILLS_DIR (inherited by every pane) names
// the read-only copy, unless the user set their own. Best effort: a failure is
// logged, never fatal.
func autoInstallSkills(cfg config.Config, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	if skillsOptedOut(cfg) {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	b, err := skills.Embedded()
	if err != nil {
		logger.Warn("rysh skills: bundled skills unreadable", "err", err)
		return
	}
	dir, rs, err := skills.Auto(b, skills.AutoConfig{
		Home: home, CodexHome: os.Getenv("CODEX_HOME"),
		RyshDir: filepath.Join(home, ".rysh"), RyshVersion: version,
	})
	if errors.Is(err, skills.ErrUnsupported) {
		logger.Info("rysh skills: not installed on this platform", "err", err)
		return
	}
	if err != nil {
		logger.Warn("rysh skills: automatic install failed", "err", err)
	}
	for _, r := range rs {
		switch r.State {
		case skills.StateInstalled, skills.StateUpdated:
			logger.Info("rysh skills: "+r.State, "target", r.Target, "skill", r.Skill)
		case skills.StateCurrent, skills.StateNoTarget:
		default:
			logger.Info("rysh skills: left as is", "target", r.Target, "skill", r.Skill, "state", r.State)
		}
	}
	if dir != "" && os.Getenv("RYSH_SKILLS_DIR") == "" {
		_ = os.Setenv("RYSH_SKILLS_DIR", dir)
	}
}
