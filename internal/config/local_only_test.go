// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

func TestLocalOnlyConfig(t *testing.T) {
	t.Chdir(tempDir(t))
	t.Cleanup(func() { localonly.Set(false) })
	for _, c := range []struct {
		body, env string
		want      bool
	}{
		{"rysh:\n  session_name: a1\n", "", false},
		{"rysh:\n  local_only: true\n", "", true},
		{"rysh:\n  local_only: false\n", "", false},
		{"rysh:\n  session_name: a1\n", "1", true},
	} {
		localonly.Set(false)
		t.Setenv(localonly.EnvVar, c.env)
		path := filepath.Join(tempDir(t), "custom.config")
		if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadFrom(path, new(strings.Builder))
		if err != nil {
			t.Fatalf("%q: %v", c.body, err)
		}
		if cfg.LocalOnly != c.want || localonly.Enabled() != c.want {
			t.Errorf("%q env %q: LocalOnly %v, Enabled %v, want %v", c.body, c.env, cfg.LocalOnly, localonly.Enabled(), c.want)
		}
		if c.want && cfg.ActivationReport {
			t.Errorf("%q: local-only left the activation report on", c.body)
		}
	}
}
