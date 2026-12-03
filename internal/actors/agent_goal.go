// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// agent_goal.go — E7-CORE. Codex goals pass-through: `##pane goal <objective>
// [@pane]` types Codex's own `/goal <objective>` into a codex pane, by the
// same route as `##ansa prompt`. Goals are Codex's feature (features.goals, on
// by default, persisted with automatic continuation;
// developers.openai.com/codex/config-reference); rysh only passes the command
// through. A last word starting with @ names the target pane; else this pane.
// No other CLI documents a goals command, so it is refused naming the CLI.
// `codex exec` has no slash commands, so this is for interactive panes.

// codexGoalMax is Codex's documented limit on an objective, in characters.
const codexGoalMax = 4000

// codexGoalLine is the line to type for objective in a pane running kind.
func codexGoalLine(kind, objective string) (string, error) {
	kind = nativeAgentKind(kind)
	if kind != nativeAgentCodex {
		if kind == "" {
			return "", fmt.Errorf("this pane runs no agent rysh started; goals are a codex feature (##codex)")
		}
		return "", fmt.Errorf("%s has no documented goals command (goals are a codex feature)", kind)
	}
	text := strings.Join(strings.Fields(objective), " ")
	if text == "" {
		return "", fmt.Errorf("the goal needs an objective")
	}
	if n := utf8.RuneCountInString(text); n > codexGoalMax {
		return "", fmt.Errorf("codex takes an objective of at most %d characters, not %d", codexGoalMax, n)
	}
	return "/goal " + text, nil
}

// handlePaneGoal is `##pane goal <objective…> [@pane]`.
func (w *WorkspaceActor) handlePaneGoal(out *strings.Builder, paneID string, args []string) {
	target := paneID
	if n := len(args); n > 1 && strings.HasPrefix(args[n-1], "@") {
		target, args = args[n-1], args[:n-1]
	}
	id := w.resolvePaneID(strings.TrimPrefix(target, "@"))
	kind := ""
	if snap := w.paneSnapshotByID(id); snap != nil && snap.Meta != nil {
		kind = strings.TrimSpace(snap.Meta[metaAgentKind])
	}
	line, err := codexGoalLine(kind, strings.Join(args, " "))
	if err != nil {
		fmt.Fprintf(out, "##pane goal: %v\n", err)
		w.failRysh("##pane goal: %v", err)
		return
	}
	_ = w.ansaSendFromPane(out, paneID, target, msg.AnsaModePrompt, line)
}
