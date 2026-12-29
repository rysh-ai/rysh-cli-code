// SPDX-License-Identifier: Apache-2.0

package hooks

// bridge.go — the claude bridge (out/gap09-design.md §3b).
//
// rysh never sees a claude tool call: claude talks to its provider itself.
// Claude Code's own hook system is the one exact source of those events, so a
// claude pane launched by rysh with `claude_bridge: true` gets a --settings
// file (ClaudeSettings) whose hooks call `rysh hook emit`. Emit maps claude's
// event onto ours and runs the workspace's hooks.yaml right there, in the
// hook's own process — never inside the daemon, so a slow hook can delay only
// the call it guards, never the session.
//
// Claude's hook contract decides the exit codes: 0 is "go on"; 2 on PreToolUse
// refuses the call and hands stderr to the model; 2 on Stop would mean "do not
// stop", so Stop never gets it — not even for input emit cannot read, which is
// why each settings line names its event (--event). Stdout is never written: on UserPromptSubmit
// claude adds it to the conversation.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/checkpoint"
)

// claudeHookTimeout is the seconds claude waits for one `rysh hook emit`.
// Above MaxTimeout, so a hook that times out is reported by rysh (and, for
// pre-tool, blocks) rather than abandoned by claude, which would fail open.
const claudeHookTimeout = int((MaxTimeout + time.Minute) / time.Second)

// emitInputLimit bounds what is read from claude (a Write's full content can
// be large; the hooks still see it, up to this size).
const emitInputLimit = 8 << 20

type claudeHook struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

type claudeMatcher struct {
	Matcher string       `json:"matcher,omitempty"`
	Hooks   []claudeHook `json:"hooks"`
}

// ClaudeSettings renders the --settings file for a bridged claude pane. The
// pane is not baked in: emit takes it from $RYSH_PANE, which every pane shell
// exports, else from claude's session id (rysh launches claude with
// --session-id <pane id>).
func ClaudeSettings(ryshBin, ryshDir, session string) ([]byte, error) {
	return ClaudeSettingsFor(ryshBin, ryshDir, session, false)
}

// ClaudeSettingsFor is ClaudeSettings for a plan-first pane when planFirst.
func ClaudeSettingsFor(ryshBin, ryshDir, session string, planFirst bool) ([]byte, error) {
	return claudeSettings(ryshBin, ryshDir, session, planFirst, "")
}

// claudeSettings renders the settings; a readRoot (reviewer panes, design 139)
// also holds the plan-first pane's reads to that tree.
func claudeSettings(ryshBin, ryshDir, session string, planFirst bool, readRoot string) ([]byte, error) {
	if ryshBin == "" || ryshDir == "" {
		return nil, errors.New("hooks: claude bridge needs the rysh binary and the .rysh directory")
	}
	if planFirst && !filepath.IsAbs(ryshBin) {
		// security-lead ledger 491 PL-1: the gate never resolves rysh from PATH.
		return nil, errors.New("hooks: the plan-first gate needs rysh by its absolute path")
	}
	base := shellQuote(ryshBin) + " hook emit --rysh-dir " + shellQuote(ryshDir)
	if session != "" {
		base += " --session " + shellQuote(session)
	}
	// Each line names its event, so even an input emit cannot read is
	// answered in that event's terms (FailureExit).
	one := func(event, suffix string) []claudeHook {
		cmd := base + " --event " + event + suffix
		return []claudeHook{{Type: "command", Command: cmd, Timeout: claudeHookTimeout}}
	}
	gate := " || exit 2"
	if planFirst {
		if readRoot != "" {
			gate = " --read-root " + shellQuote(readRoot) + gate
		}
		gate = " --plan-first" + gate
	}
	settings := map[string]any{
		"hooks": map[string][]claudeMatcher{
			// Anything but a clean 0 from rysh — not found, crashed, killed —
			// becomes 2: the gate fails closed even when rysh itself fails.
			"PreToolUse":       {{Matcher: "*", Hooks: one("PreToolUse", gate)}},
			"PostToolUse":      {{Matcher: "*", Hooks: one("PostToolUse", "")}},
			"Notification":     {{Hooks: one("Notification", "")}},
			"Stop":             {{Hooks: one("Stop", "")}},
			"UserPromptSubmit": {{Hooks: one("UserPromptSubmit", "")}},
		},
	}
	if planFirst {
		// --settings outranks the user, project and local settings files, so
		// this false wins over a disableAllHooks: true in any of them.
		settings["disableAllHooks"] = false
	}
	return json.MarshalIndent(settings, "", "  ")
}

// shellQuote quotes s for bash as one word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// claudeInput is the part of claude's hook input emit uses. TranscriptPath is
// claude's conversation file; a turn checkpoint marks where it stood
// (CHECKPOINT).
type claudeInput struct {
	HookEventName string          `json:"hook_event_name"`
	SessionID     string          `json:"session_id"`
	Cwd           string          `json:"cwd"`
	ToolName      string          `json:"tool_name"`
	ToolInput     json.RawMessage `json:"tool_input"`
	Message       string          `json:"message"`
	// NotificationType is claude's kind of Notification (permission_prompt,
	// idle_prompt, ...); absent from older claude (C2e).
	NotificationType string `json:"notification_type"`
	TranscriptPath   string `json:"transcript_path"`
}

// EmitOptions are `rysh hook emit`'s flags.
type EmitOptions struct {
	RyshDir string
	PaneID  string
	Session string
	// Event is the claude hook event the settings line was written for.
	Event string
	// PlanFirst: the pane's plan is not approved yet (E7-CORE).
	PlanFirst bool
	// ReadRoot holds a reviewer pane's reads to its PR worktree (design 139).
	ReadRoot string
	// GateDir is a governed Cursor or Kiro pane's snapshot (WriteGate), read in
	// place of RyshDir's rules inside its sandbox.
	GateDir string
}

// claudeGateEvent is the one claude event whose exit 2 refuses something.
const claudeGateEvent = "PreToolUse"

// FailureExit is the code for a call emit cannot handle (unreadable input,
// bad flags). 2 refuses a PreToolUse, and an event that cannot be named might
// be one; for every other event 0, because 2 on Stop means "do not stop".
func FailureExit(event string) int {
	if event == "" || event == claudeGateEvent || isCursorGateEvent(event) || isKiroGateEvent(event) {
		return 2
	}
	return 0
}

// Emit handles one claude hook call and returns the exit code for claude.
func Emit(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, o EmitOptions) int {
	_ = stdout // never written; see the file comment
	data, err := io.ReadAll(io.LimitReader(stdin, emitInputLimit))
	if isCursorGateEvent(o.Event) {
		return emitCursorShell(ctx, data, err, stdout, stderr, o)
	}
	if isKiroGateEvent(o.Event) {
		return emitKiroShell(ctx, data, err, stderr, o)
	}
	var in claudeInput
	if err == nil {
		err = json.Unmarshal(data, &in)
	}
	if err == nil && isCursorGateEvent(in.HookEventName) {
		// A Cursor input on a line that named no event (or another one):
		// answered, and refused if the line disagrees, in Cursor's terms.
		return emitCursorShell(ctx, data, nil, stdout, stderr, o)
	}
	if err == nil && o.Event != "" && in.HookEventName != "" && in.HookEventName != o.Event {
		err = fmt.Errorf("input is for %s, the line for %s", in.HookEventName, o.Event)
		if in.HookEventName == claudeGateEvent {
			o.Event = claudeGateEvent // either one gating is enough to refuse
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "rysh hook: unreadable hook input: %v\n", err)
		return FailureExit(o.Event)
	}
	if in.HookEventName == "" {
		in.HookEventName = o.Event
	}
	attnPane := hookAttentionPane(o.PaneID, os.Getenv("RYSH_PANE"))
	pane := strings.TrimSpace(o.PaneID)
	if pane == "" {
		pane = strings.TrimSpace(os.Getenv("RYSH_PANE"))
	}
	if pane == "" {
		pane = strings.TrimSpace(in.SessionID)
	}
	// SH-1 C2e: the pane's hook-reported prompt goes out before hooks.yaml
	// runs (HC-2), so a slow on-needs-you hook never delays it.
	if send, raised := hookAttentionOf(in); send && attnPane != "" && o.Session != "" {
		sendHookAttention(o.RyshDir, o.Session, attnPane, raised, stderr)
	}
	cfg := Load(o.RyshDir)
	env := Env{Dir: workspaceDir(o.RyshDir), Vars: []string{"RYSH_PANE=" + pane}}
	if o.Session != "" {
		env.Vars = append(env.Vars, "RYSH_SESSION="+o.Session)
	}
	p := Payload{PaneID: pane, Program: "claude", Tool: in.ToolName, Input: in.ToolInput, Cwd: in.Cwd, Reason: in.Message}

	switch in.HookEventName {
	case "PreToolUse":
		if o.PlanFirst {
			tool, err := planFirstToolOf(data)
			if err != nil || !planFirstAllowed[tool] {
				fmt.Fprintln(stderr, planFirstRefusal(tool))
				return 2
			}
		}
		if o.ReadRoot != "" {
			if why := planFirstReadScope(data, o.ReadRoot); why != "" {
				fmt.Fprintln(stderr, why)
				return 2
			}
		}
		ctx, cancel := context.WithTimeout(ctx, MaxTimeout)
		defer cancel()
		if blocked, why := cfg.Gate(ctx, PreTool, p, env); blocked {
			fmt.Fprintln(stderr, why)
			return 2
		}
	case "PostToolUse":
		report(stderr, cfg.Run(ctx, PostTool, p, env))
	case "Notification":
		report(stderr, cfg.Run(ctx, NeedsYou, p, env))
	case "Stop":
		report(stderr, cfg.Run(ctx, Finish, p, env))
	case "UserPromptSubmit":
		// One checkpoint per turn, before the turn edits anything.
		if cfg.AutoCheckpoints && in.Cwd != "" {
			if store, err := checkpoint.Open(in.Cwd, pane); err == nil {
				var err error
				if conv, ok := turnConversation(in); ok {
					_, _, err = store.SaveTurn(ctx, "turn start (claude prompt)", conv)
				} else {
					_, _, err = store.Save(ctx, "turn start (claude prompt)")
				}
				if err != nil {
					fmt.Fprintf(stderr, "rysh hook: checkpoint: %v\n", err)
				}
			}
		}
	}
	if cfg.Err != nil {
		fmt.Fprintf(stderr, "rysh hook: %v\n", cfg.Err)
	}
	return 0
}

// turnConversation is the conversation mark for a claude turn start: the
// session and the last entry of its transcript. It is taken only from the
// session's own file, <session_id>.jsonl, so a hook input can never point the
// mark (and a later rewind) at another file; anything else is no mark.
func turnConversation(in claudeInput) (checkpoint.Conversation, bool) {
	sid := strings.TrimSpace(in.SessionID)
	if in.TranscriptPath == "" || filepath.Base(in.TranscriptPath) != sid+".jsonl" {
		return checkpoint.Conversation{}, false
	}
	msg, err := checkpoint.LastTranscriptMessage(in.TranscriptPath)
	if err != nil {
		return checkpoint.Conversation{}, false
	}
	conv := checkpoint.Conversation{Program: "claude", SessionID: sid, Message: msg}
	if !conv.Valid() {
		return checkpoint.Conversation{}, false
	}
	return conv, true
}

// planFirstAllowed is what a plan-first pane may call before its plan is
// approved (E7-CORE, out/e7-core-plan-first-design.md §2.2): reading, the
// task list, questions and the plan itself. Exact claude tool names
// (code.claude.com/docs/en/tools-reference). Anything else — Bash, Write,
// Edit, NotebookEdit, Agent, every mcp__ tool, a name claude adds later — is
// refused.
var planFirstAllowed = map[string]bool{
	"Read": true, "Glob": true, "Grep": true,
	"TodoWrite": true, "TaskCreate": true, "TaskGet": true, "TaskList": true, "TaskUpdate": true,
	"EnterPlanMode": true, "ExitPlanMode": true, "AskUserQuestion": true, "ToolSearch": true,
}

// planFirstToolOf reads tool_name strictly (ledger 491 PL-2): the input must be
// one JSON object with exactly one string tool_name. A duplicate key, which
// encoding/json would settle by taking the last, is refused.
func planFirstToolOf(data []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", errors.New("hook input is not one JSON object")
	}
	tool, seen := "", false
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return "", err
		}
		key, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return "", err
		}
		if key != "tool_name" {
			continue
		}
		if seen {
			return "", errors.New("hook input names tool_name twice")
		}
		seen = true
		if err := json.Unmarshal(v, &tool); err != nil || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return "", errors.New("tool_name is not a string")
		}
	}
	if _, err := dec.Token(); err != nil {
		return "", err
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", errors.New("data after the hook input")
	}
	return tool, nil
}

var planFirstToolName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// planFirstRefusal is the reason claude hands the model. The tool name is
// claude's, so an odd one is not echoed; the tool input never is.
func planFirstRefusal(tool string) string {
	if !planFirstToolName.MatchString(tool) {
		tool = "this tool"
	}
	return "rysh plan-first: " + tool + " waits for plan approval; present the plan with ExitPlanMode and stop"
}

func report(w io.Writer, results []Result) {
	for _, r := range results {
		if r.Err != nil {
			fmt.Fprintf(w, "rysh hook %q: %v\n", r.Run, r.Err)
		}
	}
}

// workspaceDir is the directory hooks run in: the workspace root that holds
// the .rysh directory.
func workspaceDir(ryshDir string) string {
	if ryshDir == "" {
		return ""
	}
	d := strings.TrimRight(ryshDir, "/")
	if strings.HasSuffix(d, "/.rysh") {
		return strings.TrimSuffix(d, "/.rysh")
	}
	return d
}
