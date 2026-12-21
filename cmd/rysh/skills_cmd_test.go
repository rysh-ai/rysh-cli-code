// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/skills"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// Row SK: `rysh skills status|install|update|remove` and the daemon's
// first-run install. A throwaway HOME; the bundled (embedded) skills.

func skillsHome(t *testing.T) string {
	t.Helper()
	h, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wintest.SetHome(t, h)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("RYSH_NO_SKILLS", "")
	t.Setenv("RYSH_SKILLS_DIR", "")
	t.Cleanup(func() {
		_ = filepath.WalkDir(h, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
	})
	return h
}

// skillsRefusedOnWindows is the Windows half of the skills tests (WIN-T r6):
// there every skills write is refused (skills.ErrUnsupported) and nothing may
// be written under h. It checks exactly that; the install path itself is
// NOT CHECKED on windows. err nil means the caller has no error to give.
func skillsRefusedOnWindows(t *testing.T, err error, h string) {
	t.Helper()
	if err != nil && !errors.Is(err, skills.ErrUnsupported) {
		t.Fatalf("on windows: err %v, want skills.ErrUnsupported", err)
	}
	_ = filepath.WalkDir(h, func(p string, d fs.DirEntry, werr error) error {
		if werr == nil && !d.IsDir() {
			t.Errorf("on windows the refused skills write left %s", p)
		}
		return nil
	})
	t.Logf("%s: the skills install itself (the product refuses it there; the refusal is checked)", wintest.NotChecked)
}

func TestSkillsCmdInstallStatusRemove(t *testing.T) {
	h := skillsHome(t)
	var out strings.Builder
	err := runSkillsCmd(config.Config{SkillsInstall: true}, []string{"skills", "install"}, &out)
	if runtime.GOOS == "windows" {
		if err == nil {
			t.Fatal("on windows: install gave no error, want skills.ErrUnsupported")
		}
		skillsRefusedOnWindows(t, err, h)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{".claude/skills/rysh-fleet/SKILL.md", ".codex/skills/rysh-peer/SKILL.md", ".claude/skills/rysh/.rysh-managed"} {
		if _, err := os.Stat(filepath.Join(h, p)); err != nil {
			t.Errorf("install: %s missing", p)
		}
	}
	if !strings.Contains(out.String(), "installed") {
		t.Errorf("install output %q", out.String())
	}

	out.Reset()
	if err := runSkillsCmd(config.Config{SkillsInstall: true}, []string{"skills", "status"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "current") || !strings.Contains(out.String(), "automatic install: on") {
		t.Errorf("status output %q", out.String())
	}

	out.Reset()
	if err := runSkillsCmd(config.Config{SkillsInstall: true}, []string{"skills", "remove", "rysh-peer"}, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h, ".claude/skills/rysh-peer")); err == nil {
		t.Error("remove rysh-peer left it")
	}
	if _, err := os.Stat(filepath.Join(h, ".claude/skills/rysh")); err != nil {
		t.Error("remove rysh-peer removed another skill")
	}

	if err := runSkillsCmd(config.Config{SkillsInstall: true}, []string{"skills", "frobnicate"}, &out); err == nil {
		t.Error("an unknown verb must fail")
	}
}

// `update` refreshes only where the agent dir exists; `install` creates it.
func TestSkillsCmdUpdateDoesNotCreateRoots(t *testing.T) {
	h := skillsHome(t)
	var out strings.Builder
	err := runSkillsCmd(config.Config{SkillsInstall: true}, []string{"skills", "update"}, &out)
	if runtime.GOOS == "windows" {
		skillsRefusedOnWindows(t, err, h)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(h, ".claude")); err == nil {
		t.Fatal("update created ~/.claude")
	}
}

// The daemon's first run installs into the agent dirs that exist and sets
// RYSH_SKILLS_DIR to the read-only copy; opted out, it writes nothing and
// sets nothing.
func TestAutoInstallSkillsAtDaemonStart(t *testing.T) {
	h := skillsHome(t)
	if err := os.Mkdir(filepath.Join(h, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{SkillsInstall: true}
	autoInstallSkills(cfg, nil)
	dir := os.Getenv("RYSH_SKILLS_DIR")
	if runtime.GOOS == "windows" {
		if dir != "" {
			t.Fatalf("on windows: RYSH_SKILLS_DIR %q, want unset (nothing installed)", dir)
		}
		skillsRefusedOnWindows(t, nil, h)
		return
	}
	if !strings.HasPrefix(dir, filepath.Join(h, ".rysh", "skills")+"/") {
		t.Fatalf("RYSH_SKILLS_DIR %q", dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "rysh-fanout", "scripts", "ryshfan.py")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h, ".claude/skills/rysh/SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(h, ".codex")); err == nil {
		t.Fatal("the automatic install created ~/.codex")
	}

	for _, opt := range []func(){
		func() { cfg.SkillsInstall = false },
		func() { cfg.SkillsInstall = true; t.Setenv("RYSH_NO_SKILLS", "1") },
	} {
		h2 := skillsHome(t)
		if err := os.Mkdir(filepath.Join(h2, ".claude"), 0o755); err != nil {
			t.Fatal(err)
		}
		opt()
		autoInstallSkills(cfg, nil)
		if v := os.Getenv("RYSH_SKILLS_DIR"); v != "" {
			t.Errorf("opted out, RYSH_SKILLS_DIR = %q", v)
		}
		if ents, _ := os.ReadDir(h2); len(ents) != 1 {
			t.Errorf("opted out, HOME holds %d entries", len(ents))
		}
	}
}

// A user's own RYSH_SKILLS_DIR is kept.
func TestAutoInstallKeepsTheUsersSkillsDir(t *testing.T) {
	skillsHome(t)
	t.Setenv("RYSH_SKILLS_DIR", "/opt/my-skills")
	autoInstallSkills(config.Config{SkillsInstall: true}, nil)
	if v := os.Getenv("RYSH_SKILLS_DIR"); v != "/opt/my-skills" {
		t.Fatalf("RYSH_SKILLS_DIR %q", v)
	}
}
