// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A1: the first-agent-pane report is on by default; `[rysh]
// activation_report: false` turns it off.
func TestActivationReportConfig(t *testing.T) {
	t.Chdir(tempDir(t))
	for body, want := range map[string]bool{
		"rysh:\n  session_name: a1\n":                              true,
		"rysh:\n  activation_report: false\n":                      false,
		"rysh:\n  activation_report: true\n":                       true,
		"ui:\n  initial_tabs: 1\nrysh:\n  activation_report: no\n": false,
	} {
		path := filepath.Join(tempDir(t), "custom.config")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadFrom(path, new(strings.Builder))
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if cfg.ActivationReport != want {
			t.Errorf("%q: ActivationReport = %v, want %v", body, cfg.ActivationReport, want)
		}
	}
}
