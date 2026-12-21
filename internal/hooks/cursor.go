// SPDX-License-Identifier: Apache-2.0

package hooks

// cursor.go — Cursor's agent under `rysh hook emit` (CURSOR-GOV,
// new_roadmap/16 ADE-G1).
//
// Cursor's agent sends its model calls to Cursor, and no endpoint setting can
// route them through the rysh proxy, so rysh cannot see a Cursor tool call the
// way it sees a governed agent's. Cursor's own hooks are the one exact source:
// a governed Cursor pane's ~/.cursor/hooks.json (CursorHooksJSON, written by
// exec-clean into the sandbox home) runs `rysh hook emit --event
// beforeShellExecution` before every shell command.
//
// Cursor's hook contract (the installed CLI's hook runner): the answer is one
// JSON object on stdout; "permission": "deny" or exit 2 refuses the command,
// "ask" puts it to the user, and an object with no permission leaves the
// decision to Cursor's own approvals — an "allow" would skip them, so rysh
// never answers allow. With failClosed set, a hook that cannot run, times out
// or prints no JSON refuses too.
//
// The rules come from the policy's published shell rules (policy.ShellRules):
// bash.deny refuses, approval.always_gate on bash asks. The workspace's
// hooks.yaml pre-tool scripts then see the command as a Bash call, as they see
// claude's, and any refusal there refuses it.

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

// CursorShellEvent is Cursor's hook before a shell command runs.
const CursorShellEvent = "beforeShellExecution"

// cursorHookTimeout is the seconds Cursor waits for one `rysh hook emit`;
// above MaxTimeout for the same reason as claudeHookTimeout.
var cursorHookTimeout = claudeHookTimeout

// cursorShellInput is the part of Cursor's beforeShellExecution input rysh uses.
type cursorShellInput struct {
	HookEventName  string `json:"hook_event_name"`
	Command        string `json:"command"`
	Cwd            string `json:"cwd"`
	ConversationID string `json:"conversation_id"`
}

// cursorHookAnswer is Cursor's hook output; an empty one is {}.
type cursorHookAnswer struct {
	Permission   string `json:"permission,omitempty"`
	UserMessage  string `json:"user_message,omitempty"`
	AgentMessage string `json:"agent_message,omitempty"`
}

// GateShellRulesName and GateHooksName are the snapshot files in a gate dir
// (WriteGate).
const (
	GateShellRulesName = policy.ShellRulesFileName
	GateHooksName      = FileName
)

// emitCursorShell answers one beforeShellExecution call.
func emitCursorShell(ctx context.Context, data []byte, readErr error, stdout, stderr io.Writer, o EmitOptions) int {
	deny := func(why string) int {
		writeCursorAnswer(stdout, cursorHookAnswer{Permission: "deny", UserMessage: why, AgentMessage: why})
		fmt.Fprintln(stderr, why)
		return 2
	}
	var in cursorShellInput
	err := readErr
	if err == nil {
		err = json.Unmarshal(data, &in)
	}
	if err == nil && in.HookEventName != "" && in.HookEventName != CursorShellEvent {
		err = fmt.Errorf("input is for %s, the line for %s", in.HookEventName, CursorShellEvent)
	}
	if err == nil && o.Event != "" && o.Event != CursorShellEvent {
		err = fmt.Errorf("input is for %s, the line for %s", CursorShellEvent, o.Event)
	}
	if err != nil {
		return deny(fmt.Sprintf("rysh hook: unreadable hook input: %v", err))
	}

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
	verdict, rule := rules.Verdict(in.Command)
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
	input, _ := json.Marshal(map[string]string{"command": in.Command})
	p := Payload{PaneID: pane, Program: "cursor-agent", Tool: "Bash", Input: input, Cwd: in.Cwd}
	ctx, cancel := context.WithTimeout(ctx, MaxTimeout)
	defer cancel()
	if blocked, why := cfg.Gate(ctx, PreTool, p, env); blocked {
		return deny(why)
	}

	if verdict == policy.ShellAsk {
		why := fmt.Sprintf("rysh policy: %s asks a human for every shell command", rule)
		writeCursorAnswer(stdout, cursorHookAnswer{Permission: "ask", UserMessage: why, AgentMessage: why})
		return 0
	}
	writeCursorAnswer(stdout, cursorHookAnswer{})
	return 0
}

func writeCursorAnswer(w io.Writer, a cursorHookAnswer) {
	b, _ := json.Marshal(a)
	fmt.Fprintf(w, "%s\n", b)
}

// isCursorGateEvent reports whether event is a Cursor event whose refusal
// stops something.
func isCursorGateEvent(event string) bool { return event == CursorShellEvent }

// IsCursorShellEvent is isCursorGateEvent for `rysh hook emit`'s flags.
func IsCursorShellEvent(event string) bool { return isCursorGateEvent(event) }

// CursorHooksJSON renders the ~/.cursor/hooks.json of a governed Cursor pane:
// beforeShellExecution runs `<rysh> hook emit --gate-dir <gate>`, failClosed,
// so a rysh that is missing, crashes or times out refuses the command.
func CursorHooksJSON(ryshBin, gateDir string) ([]byte, error) {
	if !filepath.IsAbs(ryshBin) || !filepath.IsAbs(gateDir) {
		return nil, fmt.Errorf("hooks: the Cursor hook needs rysh and its gate dir by absolute path")
	}
	cmd := shellQuote(ryshBin) + " hook emit --gate-dir " + shellQuote(gateDir) + " --event " + CursorShellEvent
	type hook struct {
		Command    string `json:"command"`
		Type       string `json:"type"`
		Timeout    int    `json:"timeout"`
		FailClosed bool   `json:"failClosed"`
	}
	doc := struct {
		Version int               `json:"version"`
		Hooks   map[string][]hook `json:"hooks"`
	}{1, map[string][]hook{CursorShellEvent: {{Command: cmd, Type: "command", Timeout: cursorHookTimeout, FailClosed: true}}}}
	return json.MarshalIndent(doc, "", "  ")
}

// WriteGate writes the snapshot a governed Cursor pane's hook reads: the
// workspace's published shell rules (which must load: a missing or failed
// file refuses the start) and, when its run lines are approved on this
// machine, its hooks.yaml. A hooks.yaml that is broken or not approved is
// recorded as such, and every command is refused, as the claude bridge's
// gate does. It runs on the host, before the sandbox starts.
func WriteGate(ryshDir, gateDir string) error {
	rules, err := policy.LoadShellRules(policy.ShellRulesPath(ryshDir))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(gateDir, 0o700); err != nil {
		return err
	}
	if err := policy.WriteShellRules(filepath.Join(gateDir, GateShellRulesName), rules); err != nil {
		return err
	}
	cfg := Load(ryshDir)
	hooksPath := filepath.Join(gateDir, GateHooksName)
	brokenPath := filepath.Join(gateDir, gateBrokenName)
	_ = os.Remove(hooksPath)
	_ = os.Remove(brokenPath)
	switch {
	case cfg.Err != nil:
		return writeFileAtomic(brokenPath, []byte(cfg.Err.Error()+"\n"))
	case cfg.Loaded && cfg.Path != "":
		data, err := os.ReadFile(cfg.Path)
		if err != nil {
			return err
		}
		return writeFileAtomic(hooksPath, data)
	}
	return nil
}

// gateBrokenName records why the workspace's hooks.yaml cannot gate.
const gateBrokenName = "hooks.broken"

// loadGateHooks reads a gate dir's hooks snapshot. The approval was checked on
// the host when the snapshot was written (WriteGate); inside the sandbox the
// agent can read the gate dir but not write it.
func loadGateHooks(gateDir string) *Config {
	if b, err := os.ReadFile(filepath.Join(gateDir, gateBrokenName)); err == nil {
		c := Empty()
		c.Err = fmt.Errorf("%s", strings.TrimSpace(string(b)))
		return c
	}
	path := filepath.Join(gateDir, GateHooksName)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return Empty()
	}
	c, perr := parse(data)
	if err != nil {
		perr = err
	}
	if perr != nil {
		c = Empty()
		c.Err = fmt.Errorf("%s: %w", path, perr)
	}
	c.Path = path
	return c
}

func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
