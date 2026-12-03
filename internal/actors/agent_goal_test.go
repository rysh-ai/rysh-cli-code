// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
)

// E7-CORE: Codex goals pass-through. `##pane goal <objective>` types Codex's
// own /goal command into a codex pane (features.goals, on by default;
// developers.openai.com/codex/config-reference). Any other CLI documents no
// goals command, so it is refused naming the CLI.

func TestCodexGoalLine(t *testing.T) {
	got, err := codexGoalLine(nativeAgentCodex, "  ship   the\nE7 bar  ")
	if err != nil || got != "/goal ship the E7 bar" {
		t.Fatalf("codex goal = %q, %v", got, err)
	}
	for _, k := range []string{nativeAgentClaude, nativeAgentCursor, nativeAgentOpenCode, ""} {
		if _, err := codexGoalLine(k, "x"); err == nil || (k != "" && !strings.Contains(err.Error(), k)) {
			t.Errorf("%q goal accepted (or the refusal does not name it): %v", k, err)
		}
	}
	if _, err := codexGoalLine(nativeAgentCodex, "   "); err == nil {
		t.Error("an empty objective was accepted")
	}
	if _, err := codexGoalLine(nativeAgentCodex, strings.Repeat("a", codexGoalMax+1)); err == nil {
		t.Errorf("an objective over %d characters was accepted", codexGoalMax)
	}
	if got, err := codexGoalLine(nativeAgentCodex, strings.Repeat("é", codexGoalMax)); err != nil || !strings.HasPrefix(got, "/goal ") {
		t.Errorf("a %d-character objective (multi-byte) was refused: %v", codexGoalMax, err)
	}
}

// E7-CORE check of the four default ##action prompts: each names the branch,
// and each states its limit (review changes nothing, create-pr never merges,
// fix-errors and resolve-conflicts change only what their task needs).
func TestActionDefaultsStateTheirLimits(t *testing.T) {
	want := map[string]string{
		"review":            "Do not change any file",
		"create-pr":         "Do not merge",
		"fix-errors":        "Change only what the errors need",
		"resolve-conflicts": "keeping both sides' intent",
	}
	if len(actionDefaults) != len(want) {
		t.Fatalf("defaults %v, want exactly %d", actionNames(), len(want))
	}
	for name, limit := range want {
		d, ok := actionDefaults[name]
		if !ok || !strings.Contains(d, "{branch}") || !strings.Contains(d, limit) {
			t.Errorf("%s default %q lacks {branch} or %q", name, d, limit)
		}
	}
}
