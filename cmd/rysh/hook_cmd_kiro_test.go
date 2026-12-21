// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// KIRO-GOV: a governed Kiro pane's hook names its gate dir and rysh's own
// Kiro event; the gate dir is still refused beside a rysh dir or for an
// event that is not a governed agent's shell hook.
func TestParseHookEmitArgsKiroGate(t *testing.T) {
	gate := wintest.AbsPath("/h/.rysh-gate")
	o, err := parseHookEmitArgs([]string{"hook", "emit", "--gate-dir", gate, "--event", "kiroPreToolUse"})
	if err != nil || o.GateDir != gate || o.Event != "kiroPreToolUse" {
		t.Fatalf("%+v %v", o, err)
	}
	for _, bad := range [][]string{
		{"hook", "emit", "--gate-dir", gate, "--event", "PreToolUse"},
		{"hook", "emit", "--gate-dir", gate},
		{"hook", "emit", "--gate-dir", "rel", "--event", "kiroPreToolUse"},
		{"hook", "emit", "--gate-dir", gate, "--rysh-dir", wintest.AbsPath("/w/.rysh"), "--event", "kiroPreToolUse"},
	} {
		if _, err := parseHookEmitArgs(bad); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: %v", bad, err)
		}
	}
	// A broken Kiro line refuses: any exit but 2 lets Kiro run the command.
	if code := runHookCmd([]string{"hook", "emit", "--gate-dir", "rel", "--event", "kiroPreToolUse"}); code != 2 {
		t.Errorf("broken kiro line: code %d, want 2", code)
	}
}
