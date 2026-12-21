// SPDX-License-Identifier: Apache-2.0

package hooks

// kiro.go — kiro-cli under `rysh hook emit` (KIRO-GOV, ADAPTERS-REST part 2,
// new_roadmap/16 ADE-G1).
//
// kiro-cli sends its model calls to Kiro's own service, so, as with Cursor,
// rysh governs the pane through the agent's own hooks: a governed Kiro pane's
// ~/.kiro/hooks/rysh-gate.json (KiroHooksJSON, written by exec-clean into the
// sandbox home; Kiro CLI V3 loads global hooks from there in every workspace)
// runs `rysh hook emit --event kiroPreToolUse` before every shell command.
// The event name is rysh's own: Kiro's input says "PreToolUse", which is
// claude's gate event, and the two answer in different terms.
//
// Kiro's hook contract (kiro.dev/docs/hooks, read 2026-12-07): STDIN is one
// JSON object with hook_event_name, tool_name (execute_bash on macOS and
// Linux, execute_pwsh on Windows) and tool_input; exit 0 lets the tool run,
// exit 2 blocks it and gives STDERR to the agent, and any other exit, a hook
// that cannot start or one that times out only warns and lets it run: there
// is no fail-closed setting. So every refusal, and every error of rysh's own,
// is exit 2; the hook has no timeout; and what a hook process that cannot
// start at all lets through is the claim's narrow edge.
//
// approval.always_gate is refused rather than put to Kiro's ask: a JSON ask
// on stdout is read from Kiro 3.4 on, and an older V3 kiro-cli would run the
// command. Nothing is ever answered allow, so Kiro's own approvals still
// decide the rest.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// KiroShellEvent is rysh's own name for a governed Kiro pane's PreToolUse
// line.
const KiroShellEvent = "kiroPreToolUse"

// kiroInputEvent is the hook_event_name Kiro sends.
const kiroInputEvent = "PreToolUse"

// kiroShellMatcher selects Kiro's shell tools by anchored regex (Kiro's own
// example for them); a selector such as "shell" differs between harnesses.
const kiroShellMatcher = "^(execute_bash|execute_pwsh)$"

type kiroShellInput struct {
	HookEventName string `json:"hook_event_name"`
	Cwd           string `json:"cwd"`
	ToolName      string `json:"tool_name"`
	ToolInput     struct {
		Command *string `json:"command"`
	} `json:"tool_input"`
}

func isKiroGateEvent(event string) bool { return event == KiroShellEvent }

// IsGovernedShellEvent reports whether event is a governed agent's shell hook
// (Cursor's or Kiro's), the only lines that read a gate dir.
func IsGovernedShellEvent(event string) bool {
	return isCursorGateEvent(event) || isKiroGateEvent(event)
}

// emitKiroShell answers one Kiro PreToolUse call for a shell tool.
func emitKiroShell(ctx context.Context, data []byte, readErr error, stderr io.Writer, o EmitOptions) int {
	deny := func(why string) int {
		fmt.Fprintln(stderr, why)
		return 2
	}
	var in kiroShellInput
	err := readErr
	if err == nil {
		err = json.Unmarshal(data, &in)
	}
	switch {
	case err != nil:
	case in.HookEventName != kiroInputEvent:
		err = fmt.Errorf("input is for %q, the line for Kiro's %s", in.HookEventName, kiroInputEvent)
	case in.ToolName != "execute_bash" && in.ToolName != "execute_pwsh":
		err = fmt.Errorf("tool %q is not a shell tool this hook can judge", in.ToolName)
	case in.ToolInput.Command == nil || strings.TrimSpace(*in.ToolInput.Command) == "":
		err = fmt.Errorf("the shell call names no command")
	}
	if err != nil {
		return deny(fmt.Sprintf("rysh hook: unreadable hook input: %v", err))
	}
	cmd := *in.ToolInput.Command

	rulesPath, cfg := policy.ShellRulesPath(o.RyshDir), (*Config)(nil)
	if o.GateDir != "" {
		rulesPath = filepath.Join(o.GateDir, GateShellRulesName)
		cfg = loadGateHooks(o.GateDir)
	} else {
		cfg = Load(o.RyshDir)
	}
	rules, err := policy.LoadShellRules(rulesPath)
	if err != nil {
		return deny("rysh policy: " + err.Error() + " — every command is refused until then")
	}
	verdict, rule := rules.Verdict(cmd)
	if verdict == policy.ShellDeny {
		return deny(fmt.Sprintf("rysh policy: refused by %s", rule))
	}

	pane := strings.TrimSpace(o.PaneID)
	if pane == "" {
		pane = strings.TrimSpace(os.Getenv("RYSH_PANE"))
	}
	env := Env{Dir: workspaceDir(o.RyshDir), Vars: []string{"RYSH_PANE=" + pane}}
	if o.GateDir != "" {
		env.Dir = in.Cwd
	}
	if o.Session != "" {
		env.Vars = append(env.Vars, "RYSH_SESSION="+o.Session)
	}
	input, _ := json.Marshal(map[string]string{"command": cmd})
	p := Payload{PaneID: pane, Program: "kiro-cli", Tool: "Bash", Input: input, Cwd: in.Cwd}
	ctx, cancel := context.WithTimeout(ctx, MaxTimeout)
	defer cancel()
	if blocked, why := cfg.Gate(ctx, PreTool, p, env); blocked {
		return deny(why)
	}

	if verdict == policy.ShellAsk {
		return deny(fmt.Sprintf("rysh policy: %s asks a human for every shell command, and a Kiro pane cannot ask one — run it yourself in a shell pane", rule))
	}
	return 0
}

// KiroHooksJSON renders the standalone hook file of a governed Kiro pane
// (~/.kiro/hooks/rysh-gate.json, version v1): PreToolUse on Kiro's shell
// tools runs `<rysh> hook emit --gate-dir <gate>`, with no timeout, because a
// timed-out Kiro hook lets the command run.
func KiroHooksJSON(ryshBin, gateDir string) ([]byte, error) {
	if !filepath.IsAbs(ryshBin) || !filepath.IsAbs(gateDir) {
		return nil, fmt.Errorf("hooks: the Kiro hook needs rysh and its gate dir by absolute path")
	}
	type action struct {
		Type    string `json:"type"`
		Command string `json:"command"`
	}
	type hook struct {
		Name    string `json:"name"`
		Trigger string `json:"trigger"`
		Matcher string `json:"matcher"`
		Action  action `json:"action"`
		Timeout int    `json:"timeout"`
		Enabled bool   `json:"enabled"`
	}
	cmd := shellQuote(ryshBin) + " hook emit --gate-dir " + shellQuote(gateDir) + " --event " + KiroShellEvent
	doc := struct {
		Version string `json:"version"`
		Hooks   []hook `json:"hooks"`
	}{"v1", []hook{{Name: "rysh policy gate", Trigger: kiroInputEvent, Matcher: kiroShellMatcher,
		Action: action{Type: "command", Command: cmd}, Timeout: 0, Enabled: true}}}
	return json.MarshalIndent(doc, "", "  ")
}
