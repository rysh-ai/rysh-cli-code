// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBudgetFailClosedConfig(t *testing.T) {
	t.Chdir(tempDir(t))
	for body, want := range map[string]bool{
		"proxy:\n  enabled: true\n":                             false,
		"proxy:\n  enabled: true\n  budget_fail_closed: true\n": true,
	} {
		path := filepath.Join(tempDir(t), "custom.config")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadFrom(path, new(strings.Builder))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Proxy.BudgetFailClosed != want {
			t.Errorf("%q: BudgetFailClosed = %v, want %v", body, cfg.Proxy.BudgetFailClosed, want)
		}
	}
}
