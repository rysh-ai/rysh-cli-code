// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentLimitsConfig(t *testing.T) {
	t.Chdir(tempDir(t))
	path := filepath.Join(tempDir(t), "custom.config")
	if err := os.WriteFile(path, []byte("agents:\n  max_agent_panes: 12\n  max_children: 4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadFrom(path, new(strings.Builder))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agents.MaxAgentPanes != 12 || cfg.Agents.MaxChildren != 4 {
		t.Errorf("agents = %+v", cfg.Agents)
	}
}
