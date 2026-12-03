// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Row SK: the automatic skills install is on by default; `[rysh]
// skills_install: false` turns it off, and no file turns it back on.
func TestSkillsInstallConfig(t *testing.T) {
	t.Chdir(tempDir(t))
	for body, want := range map[string]bool{
		"rysh:\n  session_name: sk\n":      true,
		"rysh:\n  skills_install: false\n": false,
		"rysh:\n  skills_install: true\n":  true,
		"rysh:\n  skills_install: no\n":    false,
	} {
		path := filepath.Join(tempDir(t), "custom.config")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadFrom(path, new(strings.Builder))
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if cfg.SkillsInstall != want {
			t.Errorf("%q: SkillsInstall = %v, want %v", body, cfg.SkillsInstall, want)
		}
	}
}
