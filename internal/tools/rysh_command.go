// SPDX-License-Identifier: Apache-2.0

package tools

// rysh_command (design 008, RA3) — run a rysh system command ("##" command)
// and read its output back.
//
// Why this tool exists at all: `pane_send` publishes MsgPaneExecShell /
// MsgPaneExecPrompt DIRECTLY to the pane inbox, deliberately bypassing the
// WorkspaceActor. The "##" prefix is handled in WorkspaceActor
// (internal/actors/workspace_rysh.go), reached ONLY via MsgSubmitInput on
// rysh.ws.{session}.inbox — the same door the TUI and the web dashboard use
// (internal/web/server.go, case "submit_input").
//
// Without this tool a humanoid asked to run `##tab list` sends that literal
// string to a shell, which errors, so every structural operation (tabs, panes,
// agents, share, worktrees, cost) is unreachable from a chat app. This is the
// tool that makes "operate my rysh session from Slack/WhatsApp/Telegram" true.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

const (
	// ryshCmdMaxWindow bounds the total time spent collecting output.
	ryshCmdMaxWindow = 5 * time.Second
	// ryshCmdQuietPeriod ends collection once output stops arriving. Rysh
	// commands answer fast; this keeps the common case near-instant instead of
	// always paying the full window.
	ryshCmdQuietPeriod = 600 * time.Millisecond
	// ryshCmdMaxLines caps what is handed back to the model. Chat channels are
	// the consumer here (design 008 §8) — a `##pane list` on a 40-pane session
	// is unreadable on a phone, so we truncate with an honest tail rather than
	// silently dropping.
	ryshCmdMaxLines = 200
)

// readOnlyRyshCommands are whole commands that never mutate state, regardless
// of subcommand (e.g. `##cost`, `##cost week`).
var readOnlyRyshCommands = map[string]bool{
	"help": true, "cost": true, "snap": true, "week": true, "budget": true,
}

// readOnlyRyshVerbs are subcommands that never mutate state. `##tab list` is
// read-only; `##tab new` is not.
var readOnlyRyshVerbs = map[string]bool{
	"list": true, "ls": true, "status": true, "info": true, "show": true,
	"get": true, "preview": true, "help": true,
	"shares": true, "channels": true,
}

// RyshCommandTool executes a rysh system command via the WorkspaceActor and
// returns the command's output.
type RyshCommandTool struct {
	nc          *nats.Conn
	session     string
	defaultPane string
	// contact marks the tool of an agent driven by an outside contact (a
	// humanoid, HF-1/HF-2): its ##search carries --contact (E7-SRCH SR-2b).
	contact bool
}

// RyshCommandParams holds the parameters for a rysh system command.
type RyshCommandParams struct {
	// Command is the command body, with or without the leading "##"
	// (e.g. "tab list", "##pane new", "agent list").
	Command string `json:"command"`
	// PaneID optionally pins where the command runs and whose rysh output is
	// read back. Defaults to the caller's pane.
	PaneID string `json:"pane_id,omitempty"`
}

// NewRyshCommandTool creates a RyshCommandTool. defaultPaneID is the pane the
// command targets when the model does not name one — for a humanoid this is its
// chat output pane.
func NewRyshCommandTool(nc *nats.Conn, session, defaultPaneID string) *RyshCommandTool {
	return &RyshCommandTool{nc: nc, session: session, defaultPane: defaultPaneID}
}

// ForContact marks t as the tool of an agent driven by an outside contact and
// returns it: its ##search is scoped as a contact's, own pane at most, whatever
// pane it runs in (E7-SRCH SR-2b).
func (t *RyshCommandTool) ForContact() *RyshCommandTool {
	t.contact = true
	return t
}

// Spec returns the tool specification for the LLM.
func (t *RyshCommandTool) Spec() ToolSpec {
	schema := json.RawMessage(`{
  "type": "object",
  "properties": {
    "command": {"type": "string", "description": "The rysh system command to run, with or without the leading '##'. Examples: 'tab list', 'pane new', 'agent list', 'session info', 'cost', 'share pane view'."},
    "pane_id": {"type": "string", "description": "Optional pane UUID to run the command against. Defaults to this agent's pane."}
  },
  "required": ["command"]
}`)
	return ToolSpec{
		Name: "rysh_command",
		Description: "Run a rysh system command (a '##' command) and return its output. " +
			"This is how you operate the rysh session itself — tabs, panes, agents, sharing, " +
			"worktrees, cost. Use 'help' to discover available commands. " +
			"Read-only commands (list/status/info/show/cost) run without approval; " +
			"anything that changes state requires confirmation.",
		Parameters:       schema,
		RequiresApproval: true,
	}
}

// RequiresApproval is an allowlist: read-only/idempotent rysh commands run
// unprompted, everything else (including anything unrecognised) requires
// confirmation. Safe-by-default, matching BashTool's discipline.
func (t *RyshCommandTool) RequiresApproval(params json.RawMessage) bool {
	var p RyshCommandParams
	if err := json.Unmarshal(params, &p); err != nil {
		return true
	}
	return !ryshCommandIsReadOnly(p.Command)
}

// ryshCommandIsReadOnly reports whether a rysh command only reads state.
func ryshCommandIsReadOnly(command string) bool {
	body := normalizeRyshCommand(command)
	// A "####"-escaped command is a remote-control payload for a subscriber
	// session, not a local read — never auto-approve it.
	if strings.HasPrefix(body, "#") {
		return false
	}
	fields := strings.Fields(strings.ToLower(body))
	if len(fields) >= 2 && fields[0] == "peer" {
		switch fields[1] {
		case "tail", "state", "members", "agents", "events", "help":
			return true
		}
		if len(fields) >= 3 {
			switch fields[1] + " " + fields[2] {
			case "task list", "task show", "listen status", "project list", "board show":
				return true
			}
		}
	}
	switch len(fields) {
	case 0:
		return false
	case 1:
		return readOnlyRyshCommands[fields[0]]
	default:
		if readOnlyRyshCommands[fields[0]] {
			return true
		}
		return readOnlyRyshVerbs[fields[1]]
	}
}

// normalizeRyshCommand strips at most one leading "##" so the body can be
// re-prefixed exactly once. Stripping only one pair preserves "####cmd", which
// WorkspaceActor treats as a distinct remote-control escape — mangling it would
// silently change which session the command lands in.
func normalizeRyshCommand(command string) string {
	body := strings.TrimSpace(command)
	body = strings.TrimPrefix(body, "##")
	return strings.TrimSpace(body)
}

// ScopeAgentSearchCommand rewrites a "search ..." command body for an agent:
// any --agent the caller wrote (and its value) is dropped and
// "--agent <caller>" ("none" when the agent has no pane) goes right after
// the word, so ##search treats it as that agent's search. The fields are the
// ones the workspace splits the line into. Any other body is returned as is.
func ScopeAgentSearchCommand(body, caller string) string {
	return scopeSearchCommand(body, caller, false)
}

// ScopeContactSearchCommand is ScopeAgentSearchCommand for an agent driven by
// an outside contact: "--contact" follows the caller, so ##search gives it its
// own pane at most even when its pane is unknown or it has none (SR-2b).
func ScopeContactSearchCommand(body, caller string) string {
	return scopeSearchCommand(body, caller, true)
}

// scopeSearchCommand drops the --agent and --contact the caller wrote and puts
// "--agent <caller>" (then "--contact" for a contact's agent) after the word.
func scopeSearchCommand(body, caller string, contact bool) string {
	fields := strings.Fields(body)
	if len(fields) == 0 || fields[0] != "search" {
		return body
	}
	if caller == "" {
		caller = "none"
	}
	out := []string{"search", "--agent", caller}
	if contact {
		out = append(out, "--contact")
	}
	for i := 1; i < len(fields); i++ {
		switch f := fields[i]; {
		case f == "--agent":
			i++ // and its value
		case strings.HasPrefix(f, "--agent="), f == "--contact":
		default:
			out = append(out, f)
		}
	}
	return strings.Join(out, " ")
}

// Execute publishes the command through the WorkspaceActor and collects the
// resulting rysh output.
func (t *RyshCommandTool) Execute(ctx context.Context, params json.RawMessage) (*ToolOutput, error) {
	var p RyshCommandParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid rysh_command params: %w", err)
	}

	body := normalizeRyshCommand(p.Command)
	if body == "" {
		return ErrOutput(ErrKindValidation, "command is required"), nil
	}
	// "##>" is a pipeline event, not a system command: it bypasses the PTY and
	// is published straight to the pane's output topic. Routing one through
	// here would produce no output and confuse the caller.
	if strings.HasPrefix(body, ">") {
		return ErrOutput(ErrKindValidation,
			"'##>' pipeline events are not system commands — use pane_send to emit one"), nil
	}

	paneID := p.PaneID
	if paneID == "" {
		paneID = t.defaultPane
	}
	if paneID == "" {
		return ErrOutput(ErrKindValidation,
			"no pane to run against: pass pane_id (this agent has no default pane)"), nil
	}
	if t.nc == nil {
		return ErrOutput(ErrKindMissing, "NATS connection not available"), nil
	}

	// E7-SRCH SR-2: a search runs as this agent's own pane, whatever pane_id
	// or --agent it named, so the daemon's search: policy applies to it; a
	// contact's agent also marks it --contact (SR-2b).
	if t.contact {
		body = ScopeContactSearchCommand(body, t.defaultPane)
	} else {
		body = ScopeAgentSearchCommand(body, t.defaultPane)
	}

	// A peer request can take longer than the generic 600 ms output collector.
	// Use the same acknowledged, silent request as native agents: a timeout
	// must never be reported as "the command was accepted" for a remote post.
	fields := strings.Fields(body)
	if len(fields) > 0 && fields[0] == "peer" {
		timeout := ryshCmdMaxWindow
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
			timeout = time.Until(deadline)
		}
		if timeout <= 0 || ctx.Err() != nil {
			return ErrOutput(ErrKindTransient, "peer command cancelled"), nil
		}
		pub := msg.NewNATSPublisher(t.nc, msg.DefaultCodecRegistry())
		reply, err := pub.Request(msg.T("ws", "inbox"), &msg.MsgCLIPeerCommand{AsPaneID: paneID, Args: fields[1:]}, timeout)
		if err != nil {
			return ErrOutputf(ErrKindTransient, "peer command delivery unconfirmed: %v", err), nil
		}
		response, ok := reply.(*msg.MsgCLIResponse)
		if !ok {
			return ErrOutput(ErrKindInternal, "invalid peer command response"), nil
		}
		if !response.OK {
			return ErrOutput(ErrKindValidation, response.Error), nil
		}
		return &ToolOutput{Content: response.Output, Metadata: map[string]string{"command": "##" + body, "pane_id": paneID}}, nil
	}

	// Subscribe BEFORE publishing so fast commands cannot answer into the void.
	outCh := make(chan *nats.Msg, 256)
	sub, err := t.nc.ChanSubscribe(msg.T("pane", paneID, "output", "rysh"), outCh)
	if err != nil {
		return ErrOutputf(ErrKindTransient, "failed to subscribe to pane output: %v", err), nil
	}
	defer func() { _ = sub.Unsubscribe() }()

	// A body carrying exactly ONE leading hash is a user command (design 032):
	// it already names its vocabulary, and re-prefixing it would produce
	// "###name", which resolves to neither. A body starting "##" is what is left
	// of a "####" remote-control escape after normalizeRyshCommand took one pair
	// off, and must get that pair back.
	text := "##" + body
	if strings.HasPrefix(body, "#") && !strings.HasPrefix(body, "##") {
		text = body
	}
	data, err := json.Marshal(msg.NATSEnvelope{
		TypeTag: msg.TagSubmitInput,
		Payload: mustMarshalSubmitInput(text, paneID),
	})
	if err != nil {
		return ErrOutputf(ErrKindInternal, "failed to marshal request: %v", err), nil
	}
	// The workspace inbox is the ONLY subject whose handler understands "##".
	if err := t.nc.Publish(msg.T("ws", t.session, "inbox"), data); err != nil {
		return ErrOutputf(ErrKindTransient, "failed to send command: %v", err), nil
	}
	_ = t.nc.Flush()

	lines := collectRyshOutput(ctx, outCh)

	truncated := false
	if len(lines) > ryshCmdMaxLines {
		dropped := len(lines) - ryshCmdMaxLines
		lines = lines[:ryshCmdMaxLines]
		lines = append(lines, fmt.Sprintf("… (%d more lines truncated)", dropped))
		truncated = true
	}

	content := strings.TrimRight(strings.Join(lines, "\n"), "\n")
	if content == "" {
		// Not an error: some commands are silent on success. Say so plainly
		// rather than returning an empty string the model has to guess about.
		content = fmt.Sprintf("(no output within %s — the command was accepted)", ryshCmdMaxWindow)
	}

	return &ToolOutput{
		Content: content,
		Metadata: map[string]string{
			"command":   text,
			"pane_id":   paneID,
			"truncated": fmt.Sprintf("%t", truncated),
		},
	}, nil
}

// mustMarshalSubmitInput builds the MsgSubmitInput payload. The struct is
// plain data, so marshalling cannot fail; errors are surfaced by the caller's
// envelope marshal.
func mustMarshalSubmitInput(text, paneID string) []byte {
	b, _ := json.Marshal(&msg.MsgSubmitInput{
		Text: text, Mode: "shell", PaneID: paneID,
		// An agent running a ## command is not a human typing in that pane.
		Programmatic: true,
	})
	return b
}

// collectRyshOutput gathers rysh-conversation output until the stream goes
// quiet, the overall window expires, or the context is cancelled.
func collectRyshOutput(ctx context.Context, outCh <-chan *nats.Msg) []string {
	var lines []string
	deadline := time.NewTimer(ryshCmdMaxWindow)
	defer deadline.Stop()
	quiet := time.NewTimer(ryshCmdQuietPeriod)
	defer quiet.Stop()

	for {
		select {
		case m := <-outCh:
			if content, ok := decodeRyshOutput(m.Data); ok && content != "" {
				lines = append(lines, strings.Split(strings.TrimRight(content, "\n"), "\n")...)
			}
			if !quiet.Stop() {
				select {
				case <-quiet.C:
				default:
				}
			}
			quiet.Reset(ryshCmdQuietPeriod)
		case <-quiet.C:
			return lines
		case <-deadline.C:
			return lines
		case <-ctx.Done():
			return lines
		}
	}
}

// decodeRyshOutput extracts the content of a ConversationMessage carried on a
// pane's rysh output topic.
func decodeRyshOutput(data []byte) (string, bool) {
	var env msg.NATSEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return "", false
	}
	var appended msg.MsgConversationAppend
	if err := json.Unmarshal(env.Payload, &appended); err != nil {
		return "", false
	}
	if appended.Message == nil {
		return "", false
	}
	return appended.Message.Content, true
}
