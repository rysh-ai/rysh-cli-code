// SPDX-License-Identifier: Apache-2.0

package mcpserve

// Package mcpserve is the tool set of `rysh mcp serve`, a stdio MCP server for
// rysh itself (design 067); cmd/rysh serves it over stdio, or over HTTP on a
// loopback address with a bearer token and pane-state events (T3-5).
//
// The company server (company_mcp.go) gives agents INSIDE a session the
// company's data. This one faces the other way: an outside client — Claude
// Code, Cursor, Claude Desktop — reads and drives one running session.
//
//   - Read tools are always on: panes and their state, a pane's screen, a
//     claude pane's transcript (timeline summaries, never tool output), the
//     model catalogue, the board, the channels.
//   - Write tools exist only with --allow-write, and tools/list shows exactly
//     what is enabled. Every write asks the daemon's policy gate first
//     (MsgCLIMCPGate): a gated call fails, it is never auto-approved, and the
//     attempt is audited with the caller marked "mcp".
//   - Writes reuse the doors a human's commands use: the pane inbox `rysh send`
//     writes (never ansa), the silent board post, the ## command table for
//     starting panes, and the humanoid's own governance for channel sends.
//
// Never exposed: secret values, ##secret/##var contents, pane env, histories,
// pane meta beyond the attention state, the channel-state store.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/actors"
	"github.com/rysh-ai/rysh-cli-code/internal/board"
	"github.com/rysh-ai/rysh-cli-code/internal/chatsearch"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/timeline"
)

const (
	mcpReadDefaultLines  = 50
	mcpReadMaxLines      = 500
	mcpBoardDefault      = 20
	mcpBoardMax          = 200
	mcpTranscriptDefault = 30
	mcpTranscriptMax     = 200
	mcpWaitDefault       = 60 * time.Second
	WaitMax              = 600 * time.Second
	// mcpScreenReads bounds concurrent VT reads in list_panes.
	mcpScreenReads = 4

	stateWorking  = "working"
	stateIdle     = "idle"
	stateNeedsYou = "needs-you"
	stateExited   = "exited"
)

// Backend is what the tools need from a running session. liveSession
// talks NATS through internal/cli; tests use a fake.
type Backend interface {
	Snapshot(ctx context.Context) (*domain.WorkspaceSnapshot, error)
	PaneOutput(ctx context.Context, paneID string) (*domain.PaneSnapshot, error)
	PaneScreen(ctx context.Context, paneID string) (*msg.MsgPaneVTReply, error)
	Board(ctx context.Context, boardID string, limit int) (*board.QueryReply, error)
	Humanoids(ctx context.Context) ([]msg.HumanoidInfo, error)
	WatchProcess(ctx context.Context, paneID string) (<-chan msg.MsgPaneProcess, func(), error)

	Gate(ctx context.Context, req *msg.MsgCLIMCPGate) (*msg.MsgCLIResponse, error)
	SendInput(ctx context.Context, paneID, text, mode string) error
	BoardPost(ctx context.Context, asPane, text, threadID, boardID string) (*msg.MsgCLIResponse, error)
	ChannelSend(ctx context.Context, humanoid string, req *msg.MsgHumanoidMCPSend) (*msg.MsgHumanoidMCPSendReply, error)
	RyshCommand(ctx context.Context, paneID, command string) (*msg.MsgCLIResponse, error)
	// InterruptPane writes one key to the pane's terminal (stop_pane): Esc
	// ends an agent CLI's turn, Ctrl-C a shell's foreground job.
	InterruptPane(ctx context.Context, paneID string, key []byte) error

	// Models is the session's model catalogue (.rysh/llms, as ##llm list).
	Models(ctx context.Context) ([]Model, error)
	// Transcript reads one claude session's transcript as timeline events,
	// oldest first. sessionID is a canonical uuid, checked by the caller.
	Transcript(ctx context.Context, sessionID string) ([]timeline.Event, error)

	// Redact asks the daemon to redact text as it redacts chat output
	// (SecretNAT detectors plus the session's registered values). An error
	// means nothing may be shown (fail closed).
	Redact(ctx context.Context, text string) (string, error)
}

// Model is one catalogue entry as list_models shows it.
type Model struct {
	Ref         string `json:"ref"`   // provider/name, what ##pane model takes
	Model       string `json:"model"` // the provider's model id
	Description string `json:"description,omitempty"`
	Effort      string `json:"effort,omitempty"`
	Enabled     bool   `json:"enabled"`
	Runnable    bool   `json:"runnable"` // rysh has an executor for the provider
}

// callerPane is implemented by a Backend that knows the pane its MCP client
// runs in ($RYSH_PANE); search_chats is scoped to it.
type callerPane interface {
	CallerPane() string
}

// Tools answers tools/list and tools/call for one session.
type Tools struct {
	b          Backend
	allowWrite bool
	// noBrowser: no browser tools at all (WithoutBrowserTools, the --http server).
	noBrowser bool
	// caller is who the daemon's gate and audit line say asked: "mcp" (stdio,
	// the hosted agent API) or "mcp-http" (WithCaller, the --http server).
	caller string
	// approvalWait offers wait_approval on send_input and stop_pane
	// (WithApprovalWait: the local servers; not the hosted agent API).
	approvalWait bool
	// poll is how often wait_for_pane_state re-reads the pane.
	Poll time.Duration
}

func New(b Backend, allowWrite bool) *Tools {
	return &Tools{b: b, allowWrite: allowWrite, Poll: time.Second, caller: "mcp"}
}

// WithApprovalWait lets send_input and stop_pane ask to wait for the human
// in the session when the policy holds them (T3-5b, design 067).
func (t *Tools) WithApprovalWait() *Tools {
	t.approvalWait = true
	return t
}

// WithCaller names who asks in every gate request and so in the session's MCP
// audit log (AU-2: the --http server is "mcp-http").
func (t *Tools) WithCaller(caller string) *Tools {
	if caller != "" {
		t.caller = caller
	}
	return t
}

// ToolSpec is one tool as tools/list shows it.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

var ReadToolSpecs = []ToolSpec{
	{
		Name:        "list_panes",
		Description: "Every tab and pane in the rysh session: id, title, given-name, agent kind (claude, codex, shell, rysh-agent, humanoid, program), and state — working, idle or needs-you (waiting on a human: an approval, a question or an agent CLI's prompt). Optional tab filter (id or title). Archived panes are left out unless include_archived is true.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"tab":{"type":"string","description":"only this tab (id or title)"},"include_archived":{"type":"boolean","description":"also list archived panes, marked archived"}},"additionalProperties":false}`),
	},
	{
		Name:        "read_pane",
		Description: "Read a pane: its live screen when an interactive program (claude, vim, …) owns it, otherwise the last N lines of its output. Plain text, escape codes stripped. pane is an id, given-name or title.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"pane":{"type":"string"},"lines":{"type":"integer","minimum":1,"maximum":500,"description":"last N lines (default 50)"},"source":{"type":"string","enum":["auto","screen","output"],"description":"default auto"}},"required":["pane"],"additionalProperties":false}`),
	},
	{
		Name:        "read_board",
		Description: "The most recent threads on the session's agents board (who posted, text, replies). Optional board id and thread limit.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"board":{"type":"string","description":"board id; default the session board"},"limit":{"type":"integer","minimum":1,"maximum":200,"description":"at most this many threads (default 20)"}},"additionalProperties":false}`),
	},
	{
		Name:        "list_channels",
		Description: "The session's humanoids and their external channels (slack, email, telegram, …): connected or not, and governance — ai (sends on its own) or human (every send is a draft the owner approves).",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	},
	{
		Name:        "list_models",
		Description: "The session's model catalogue (.rysh/llms, as ##llm list): ref (provider/name, what a pane's model is set to), the provider's model id, and whether it is enabled and runnable here.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	},
	{
		Name:        "read_transcript",
		Description: "A claude pane's conversation as a timeline, newest last: prompts, replies, tool calls (one bounded line each) and approvals. Tool output is never included. pane is an id, given-name or title; limit is the last N events (default 30, at most 200).",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"pane":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":200,"description":"last N events (default 30)"}},"required":["pane"],"additionalProperties":false}`),
	},
	{
		Name:        "search_chats",
		Description: "Search what was said in the session: pane output, claude/codex transcripts and the shell history. Case-insensitive literal (regex: RE2). Secrets are redacted before matching; a query that looks like a secret is refused. Your search scope is set by the session's policy (search.agent_scope: own_pane, session or all_sessions); an argument outside it is refused. At most 200 hits.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"regex":{"type":"boolean"},"pane":{"type":"string","description":"only this pane (id or given-name)"},"session":{"type":"string","description":"another session by name"},"all_sessions":{"type":"boolean"}},"required":["query"],"additionalProperties":false}`),
	},
	{
		Name:        "wait_for_pane_state",
		Description: "Block until a pane reaches a state — idle, needs-you, or exited (its foreground program ended) — or the timeout passes. Returns the state reached and whether it was the one asked for. Use it instead of polling list_panes.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"pane":{"type":"string"},"state":{"type":"string","enum":["idle","needs-you","exited"]},"timeout_seconds":{"type":"number","minimum":0,"maximum":600,"description":"default 60"}},"required":["pane","state"],"additionalProperties":false}`),
	},
}

var WriteToolSpecs = []ToolSpec{
	{
		Name:        "send_input",
		Description: "Type one line into a pane and submit it, exactly as `rysh send` does: a shell command (default) or a prompt. Passes the session's policy gate first; a gated input is refused, never auto-approved.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"pane":{"type":"string"},"input":{"type":"string"},"mode":{"type":"string","enum":["shell","prompt"]}},"required":["pane","input"],"additionalProperties":false}`),
	},
	{
		Name:        "board_post",
		Description: "Post to the agents board as a named pane (as_pane is required: a post names its poster). Optional thread to reply under.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"as_pane":{"type":"string"},"text":{"type":"string"},"thread":{"type":"string"},"board":{"type":"string"}},"required":["as_pane","text"],"additionalProperties":false}`),
	},
	{
		Name:        "channel_send",
		Description: "Send a message on a humanoid's channel. On a human-governed channel this only creates a draft that the owner approves in rysh; it never sends. The result says sent or drafted.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"humanoid":{"type":"string"},"channel":{"type":"string"},"to":{"type":"string","description":"recipient id (channel, chat or address)"},"text":{"type":"string"},"thread":{"type":"string"}},"required":["humanoid","channel","to","text"],"additionalProperties":false}`),
	},
	{
		Name:        "start_pane",
		Description: "Start a pane: a shell, an interactive claude with an optional first prompt, or a named rysh agent (.rysh/agents/<name>). near_pane places it next to that pane.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string","enum":["shell","claude","agent"]},"prompt":{"type":"string"},"agent":{"type":"string"},"near_pane":{"type":"string"}},"required":["kind"],"additionalProperties":false}`),
	},
	{
		Name:        "stop_pane",
		Description: "Stop what a pane is doing now: an agent CLI (claude, codex, …) gets Esc, which ends its current turn and keeps the conversation; a shell or program pane gets Ctrl-C. The pane stays open. Passes the session's policy gate first.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"pane":{"type":"string"}},"required":["pane"],"additionalProperties":false}`),
	},
	{
		Name:        "archive_pane",
		Description: "Archive a pane (an agent chat): hidden from the session and from list_panes, kept running with its conversation, restorable with unarchive_pane. Passes the session's policy gate first.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"pane":{"type":"string"}},"required":["pane"],"additionalProperties":false}`),
	},
	{
		Name:        "unarchive_pane",
		Description: "Restore an archived pane: shown again, and its agent resumed if a restart stopped it. Passes the session's policy gate first.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"pane":{"type":"string"}},"required":["pane"],"additionalProperties":false}`),
	},
}

func isWriteTool(name string) bool {
	for _, s := range WriteToolSpecs {
		if s.Name == name {
			return true
		}
	}
	return false
}

// specs is exactly what is enabled.
func (t *Tools) Specs() []ToolSpec {
	out := append([]ToolSpec(nil), ReadToolSpecs...)
	if t.allowWrite {
		for _, s := range WriteToolSpecs {
			if t.approvalWait && (s.Name == "send_input" || s.Name == "stop_pane") {
				s = withWaitApproval(s)
			}
			out = append(out, s)
		}
	}
	if t.browserTools() {
		out = append(out, BrowserReadToolSpecs...)
		if t.allowWrite {
			out = append(out, BrowserDriveToolSpecs...)
		}
	}
	return out
}

// withWaitApproval is spec with the optional wait_approval argument.
func withWaitApproval(spec ToolSpec) ToolSpec {
	var schema map[string]any
	if json.Unmarshal(spec.InputSchema, &schema) != nil {
		return spec
	}
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		return spec
	}
	props["wait_approval"] = map[string]any{
		"type":        "boolean",
		"description": "If the session's policy holds this write for approval, wait (up to 2 minutes) for the human in the session to approve or deny it instead of failing at once. The client cannot answer the approval.",
	}
	b, err := json.Marshal(schema)
	if err != nil {
		return spec
	}
	spec.InputSchema = b
	spec.Description += " With wait_approval, a held write waits for the human in the session."
	return spec
}

type sessionToolArgs struct {
	Tab      string   `json:"tab"`
	Pane     string   `json:"pane"`
	Lines    int      `json:"lines"`
	Source   string   `json:"source"`
	Board    string   `json:"board"`
	Limit    int      `json:"limit"`
	State    string   `json:"state"`
	Timeout  *float64 `json:"timeout_seconds"`
	Input    string   `json:"input"`
	// WaitApproval: wait for the session's human on a held write (T3-5b).
	WaitApproval bool `json:"wait_approval"`
	Mode     string   `json:"mode"`
	AsPane   string   `json:"as_pane"`
	Text     string   `json:"text"`
	Thread   string   `json:"thread"`
	Humanoid string   `json:"humanoid"`
	Channel  string   `json:"channel"`
	To       string   `json:"to"`
	Kind     string   `json:"kind"`
	Prompt   string   `json:"prompt"`
	Agent    string   `json:"agent"`
	NearPane string   `json:"near_pane"`
	// IncludeArchived lists archived panes too (list_panes, ARCH).
	IncludeArchived bool   `json:"include_archived"`
	Query           string `json:"query"`
	Regex           bool   `json:"regex"`
	Session         string `json:"session"`
	AllSess         bool   `json:"all_sessions"`
}

// call runs one tool. The text is JSON on success; isErr marks a failure the
// client should read as such.
func (t *Tools) Call(ctx context.Context, name string, raw json.RawMessage) (string, bool) {
	// One form of the args from here on: what is parsed and run is what the
	// gate digests and the approval pane shows (security-lead 15446 F-3).
	raw, err := msg.MCPGateArgs(raw)
	if err != nil {
		return "invalid arguments: " + err.Error(), true
	}
	known := false
	for _, s := range append(append([]ToolSpec(nil), ReadToolSpecs...), WriteToolSpecs...) {
		if s.Name == name {
			known = true
		}
	}
	if isBrowserTool(name) {
		if isBrowserDriveTool(name) && !t.allowWrite {
			return fmt.Sprintf("%s is a write tool and this server is read-only; start it with `%s mcp serve --allow-write`", name, progname.Name()), true
		}
		out, err := t.browserCall(ctx, name, raw)
		if err != nil {
			return err.Error(), true
		}
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return "could not encode the answer: " + err.Error(), true
		}
		return string(b), false
	}
	if !known {
		return fmt.Sprintf("unknown tool %q", name), true
	}
	if isWriteTool(name) && !t.allowWrite {
		return fmt.Sprintf("%s is a write tool and this server is read-only; start it with `%s mcp serve --allow-write`", name, progname.Name()), true
	}
	var a sessionToolArgs
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
	}
	if a.WaitApproval && (!t.approvalWait || (name != "send_input" && name != "stop_pane")) {
		return fmt.Sprintf("%s takes no wait_approval on this server; only the local rysh mcp serve offers it, on send_input and stop_pane", name), true
	}
	var out any
	switch name {
	case "list_panes":
		out, err = t.listPanes(ctx, a)
	case "read_pane":
		out, err = t.readPane(ctx, a)
	case "read_board":
		out, err = t.readBoard(ctx, a)
	case "list_channels":
		out, err = t.listChannels(ctx)
	case "list_models":
		out, err = t.listModels(ctx)
	case "read_transcript":
		out, err = t.readTranscript(ctx, a)
	case "wait_for_pane_state":
		out, err = t.waitForPaneState(ctx, a)
	case "search_chats":
		out, err = t.searchChats(ctx, a)
	case "send_input":
		out, err = t.sendInput(ctx, raw, a)
	case "board_post":
		out, err = t.boardPost(ctx, raw, a)
	case "channel_send":
		out, err = t.channelSend(ctx, raw, a)
	case "start_pane":
		out, err = t.startPane(ctx, raw, a)
	case "stop_pane":
		out, err = t.stopPane(ctx, raw, a)
	case "archive_pane", "unarchive_pane":
		out, err = t.archivePane(ctx, name, raw, a)
	}
	if err != nil {
		return err.Error(), true
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "could not encode the answer: " + err.Error(), true
	}
	return string(b), false
}

// --- models and transcripts ---------------------------------------------------

func (t *Tools) listModels(ctx context.Context) (any, error) {
	ms, err := t.b.Models(ctx)
	if err != nil {
		return nil, err
	}
	if ms == nil {
		ms = []Model{}
	}
	return map[string]any{"models": ms}, nil
}

// claudeSessionMeta is the pane meta key naming a claude pane's session. It is
// read here to find the transcript and never shown.
const claudeSessionMeta = "claude.session_id"

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (t *Tools) readTranscript(ctx context.Context, a sessionToolArgs) (any, error) {
	limit := a.Limit
	switch {
	case limit == 0:
		limit = mcpTranscriptDefault
	case limit < 0 || limit > mcpTranscriptMax:
		return nil, fmt.Errorf("limit must be 1..%d", mcpTranscriptMax)
	}
	snap, err := t.b.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	p, err := resolvePane(snap, a.Pane)
	if err != nil {
		return nil, err
	}
	if p.Program != "claude" {
		return nil, fmt.Errorf("read_transcript reads claude panes; %s is %s (use read_pane)", p.ID, paneKind(p))
	}
	sid := p.Meta[claudeSessionMeta]
	if !canonicalUUID.MatchString(sid) {
		return nil, fmt.Errorf("pane %s has no claude session rysh can read", p.ID)
	}
	if err := t.transcriptScope(ctx, p.ID); err != nil {
		return nil, err
	}
	evs, err := t.b.Transcript(ctx, sid)
	if err != nil {
		return nil, err
	}
	if len(evs) > limit {
		evs = evs[len(evs)-limit:]
	}
	if evs, err = t.redactEvents(ctx, evs); err != nil {
		return nil, err
	}
	if evs == nil {
		evs = []timeline.Event{}
	}
	return map[string]any{"pane": p.ID, "source": timeline.SourceClaude, "events": evs}, nil
}

// transcriptScope asks the daemon whether the calling pane may read pane's
// transcript under the search: policy, as search_chats does (security-lead
// ledger 573 RT-1). No answer, or a refusal, means nothing is read.
func (t *Tools) transcriptScope(ctx context.Context, pane string) error {
	caller := ""
	if c, ok := t.b.(callerPane); ok {
		caller = c.CallerPane()
	}
	agent := caller
	if agent == "" {
		agent = "none"
	}
	if !searchArgRe.MatchString(agent) || !searchArgRe.MatchString(pane) {
		return errors.New("pane must be a pane id")
	}
	resp, err := t.b.RyshCommand(ctx, caller, "search --agent "+agent+" --transcript-of "+pane)
	if err != nil {
		return fmt.Errorf("the session did not check the search policy, so the transcript is not read: %v", err)
	}
	if !resp.OK {
		text := resp.Error
		if text == "" {
			text = strings.TrimSpace(resp.Output)
		}
		return errors.New(text)
	}
	return nil
}

// redactEvents passes the summaries read_transcript returns through the
// daemon's redaction in one block, as read_pane does (SR-4). A summary is one
// line; a newline inside one becomes a space so the block splits back one
// summary per line. No answer, or a block that does not split back, means no
// events.
func (t *Tools) redactEvents(ctx context.Context, evs []timeline.Event) ([]timeline.Event, error) {
	if len(evs) == 0 {
		return evs, nil
	}
	lines := make([]string, len(evs))
	for i, e := range evs {
		lines[i] = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(e.Summary)
	}
	red, err := t.b.Redact(ctx, strings.Join(lines, "\n"))
	if err != nil {
		return nil, fmt.Errorf("the session did not redact the transcript, so it is not shown: %v", err)
	}
	back := strings.Split(red, "\n")
	if len(back) != len(evs) {
		return nil, errors.New("the session's redaction changed the transcript's shape, so it is not shown")
	}
	out := make([]timeline.Event, len(evs))
	for i, e := range evs {
		e.Summary = back[i]
		out[i] = e
	}
	return out, nil
}

// --- panes ---------------------------------------------------------------------

type mcpPane struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	GivenName   string `json:"given_name,omitempty"`
	Kind        string `json:"kind"`
	Program     string `json:"program,omitempty"`
	Mode        string `json:"mode,omitempty"`
	State       string `json:"state"`
	StateReason string `json:"state_reason,omitempty"`
	Active      bool   `json:"active,omitempty"`
	Archived    bool   `json:"archived,omitempty"`
}

type mcpTab struct {
	ID    string    `json:"id"`
	Title string    `json:"title"`
	Panes []mcpPane `json:"panes"`
}

// agentCLIs are the agent programs a pane can run whose idle screen is a
// prompt, not work: an idle claude is idle, an idle `make` is not a thing.
var agentCLIs = map[string]bool{
	"claude": true, "codex": true, "gemini": true, "cursor-agent": true,
	"opencode": true, "aider": true, "goose": true, "amp": true, "qwen": true,
}

func paneKind(p domain.PaneSnapshot) string {
	switch {
	case p.PaneType == paneTypeApproval:
		return "approval"
	case p.RegisteredHumanoid != "":
		return "humanoid"
	case agentCLIs[p.Program]:
		return p.Program
	case p.Program != "":
		return "program"
	case p.Mode == "prompt":
		return "rysh-agent"
	default:
		return "shell"
	}
}

// paneTypeApproval is an ephemeral approval pane (actors.ApprovalPaneActor).
const paneTypeApproval = "approval"

// publicGivenName is the pane's given-name as MCP shows it. An approval pane's
// given-name carries its request id and answer subject (for the TUI); no MCP
// client or event sees it (AW-4).
func publicGivenName(p domain.PaneSnapshot) string {
	if p.PaneType == paneTypeApproval {
		return ""
	}
	return p.GivenName
}

// refuseApprovalPane refuses an approval pane as a write target: an MCP
// client never answers an approval, its own or anyone's (AW-4).
func refuseApprovalPane(p domain.PaneSnapshot) error {
	if p.PaneType == paneTypeApproval {
		return fmt.Errorf("pane %s is an approval pane; an MCP write never answers an approval", p.ID)
	}
	return nil
}

// paneState classifies a pane from its snapshot and, for a pane with a
// foreground program, its screen. needs-you comes from the pane's own
// attention state (root-order-044 #3); working for an agent CLI is the footer
// test the fleet watcher uses; any other foreground program is working.
func paneState(p domain.PaneSnapshot, screen []string) (state, reason string) {
	if why, ok := domain.PaneNeedsYou(p.Meta); ok {
		return stateNeedsYou, why
	}
	if p.Program != "" {
		if !agentCLIs[p.Program] {
			return stateWorking, "running " + p.Program
		}
		if actors.ScreenShowsWork(screen) {
			return stateWorking, ""
		}
		return stateIdle, ""
	}
	switch strings.TrimSpace(p.Status) {
	case "", "idle", "done", "error":
		return stateIdle, ""
	default:
		return stateWorking, p.Status
	}
}

func allPanes(snap *domain.WorkspaceSnapshot) []domain.PaneSnapshot {
	var out []domain.PaneSnapshot
	for i := range snap.Tabs {
		for p := range domain.PanesInTab(&snap.Tabs[i]) {
			out = append(out, *p)
		}
	}
	return out
}

// resolvePane finds a pane by id, then a unique given-name, then a unique
// title. An ambiguous name is an error, never a guess.
func resolvePane(snap *domain.WorkspaceSnapshot, ref string) (domain.PaneSnapshot, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return domain.PaneSnapshot{}, errors.New("a pane (id, given-name or title) is required")
	}
	panes := allPanes(snap)
	for _, p := range panes {
		if p.ID == ref {
			return p, nil
		}
	}
	for _, field := range []func(domain.PaneSnapshot) string{
		func(p domain.PaneSnapshot) string { return publicGivenName(p) },
		func(p domain.PaneSnapshot) string { return p.Title },
	} {
		var hits []domain.PaneSnapshot
		for _, p := range panes {
			if field(p) == ref {
				hits = append(hits, p)
			}
		}
		if len(hits) == 1 {
			return hits[0], nil
		}
		if len(hits) > 1 {
			return domain.PaneSnapshot{}, fmt.Errorf("%q names %d panes; use the pane id", ref, len(hits))
		}
	}
	return domain.PaneSnapshot{}, fmt.Errorf("pane not found: %s", ref)
}

func (t *Tools) screenRows(ctx context.Context, paneID string) []string {
	vt, err := t.b.PaneScreen(ctx, paneID)
	if err != nil || vt == nil {
		return nil
	}
	return vt.Screen
}

func (t *Tools) classify(ctx context.Context, p domain.PaneSnapshot) (string, string) {
	var screen []string
	if p.Program != "" && agentCLIs[p.Program] {
		if _, needs := domain.PaneNeedsYou(p.Meta); !needs {
			screen = t.screenRows(ctx, p.ID)
		}
	}
	return paneState(p, screen)
}

func (t *Tools) listPanes(ctx context.Context, a sessionToolArgs) (any, error) {
	snap, err := t.b.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	type slot struct {
		tab, pane int
		p         domain.PaneSnapshot
	}
	var tabs []mcpTab
	var slots []slot
	for i := range snap.Tabs {
		tab := &snap.Tabs[i]
		if a.Tab != "" && a.Tab != tab.ID && a.Tab != tab.Title {
			continue
		}
		mt := mcpTab{ID: tab.ID, Title: tab.Title, Panes: []mcpPane{}}
		for p := range domain.PanesInTab(tab) {
			archived := strings.TrimSpace(p.Meta[metaPaneArchived]) != ""
			if archived && !a.IncludeArchived {
				continue
			}
			mt.Panes = append(mt.Panes, mcpPane{
				ID: p.ID, Title: p.Title, GivenName: publicGivenName(*p), Kind: paneKind(*p),
				Program: p.Program, Mode: p.Mode, Active: p.ID == snap.ActivePaneID, Archived: archived,
			})
			slots = append(slots, slot{tab: len(tabs), pane: len(mt.Panes) - 1, p: *p})
		}
		tabs = append(tabs, mt)
	}
	if a.Tab != "" && len(tabs) == 0 {
		return nil, fmt.Errorf("tab not found: %s", a.Tab)
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, mcpScreenReads)
	for _, s := range slots {
		wg.Add(1)
		sem <- struct{}{}
		go func(s slot) {
			defer wg.Done()
			defer func() { <-sem }()
			st, why := t.classify(ctx, s.p)
			tabs[s.tab].Panes[s.pane].State = st
			tabs[s.tab].Panes[s.pane].StateReason = why
		}(s)
	}
	wg.Wait()
	return map[string]any{"tabs": tabs}, nil
}

func clampInt(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

func plainLines(rows []string) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, strings.TrimRight(actors.StripANSI(r), " "))
	}
	return out
}

func lastLines(lines []string, n int) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

func (t *Tools) readPane(ctx context.Context, a sessionToolArgs) (any, error) {
	snap, err := t.b.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	p, err := resolvePane(snap, a.Pane)
	if err != nil {
		return nil, err
	}
	n := clampInt(a.Lines, mcpReadDefaultLines, mcpReadMaxLines)
	source := a.Source
	if source == "" {
		source = "auto"
	}
	if source != "auto" && source != "screen" && source != "output" {
		return nil, fmt.Errorf("source must be auto, screen or output")
	}
	if source != "output" {
		vt, err := t.b.PaneScreen(ctx, p.ID)
		if err == nil && vt != nil && (vt.Interactive || source == "screen") {
			lines, err := t.redactLines(ctx, lastLines(plainLines(vt.Screen), n))
			if err != nil {
				return nil, err
			}
			return map[string]any{"pane": p.ID, "source": "screen", "lines": lines}, nil
		}
		if source == "screen" {
			return nil, fmt.Errorf("could not read the screen of pane %s: %v", p.ID, err)
		}
	}
	ps, err := t.b.PaneOutput(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	text := ps.Output
	if text == "" {
		text = ps.ShellOutput
	}
	lines, err := t.redactLines(ctx, lastLines(plainLines(strings.Split(text, "\n")), n))
	if err != nil {
		return nil, err
	}
	return map[string]any{"pane": p.ID, "source": "output", "lines": lines}, nil
}

// redactLines passes what read_pane returns through the daemon's redaction
// (E7-SRCH SR-4), whole, so a multi-line detector sees the block. No answer
// means no lines.
func (t *Tools) redactLines(ctx context.Context, lines []string) ([]string, error) {
	if len(lines) == 0 {
		return lines, nil
	}
	red, err := t.b.Redact(ctx, strings.Join(lines, "\n"))
	if err != nil {
		return nil, fmt.Errorf("the session did not redact the pane text, so it is not shown: %v", err)
	}
	return strings.Split(red, "\n"), nil
}

// --- search ------------------------------------------------------------------------

// searchArgRe is a session name or pane reference that ##search reads as one
// word and never as a flag.
var searchArgRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:-]*$`)

// searchChats runs `##search --agent <caller> --json …` as the calling pane.
// The daemon applies the search: policy to the caller (and SR-2 to a
// contact-driven one) and refuses an out-of-scope argument; this side only
// keeps every argument a single word that cannot become a flag.
func (t *Tools) searchChats(ctx context.Context, a sessionToolArgs) (any, error) {
	query := strings.TrimSpace(a.Query)
	if query == "" {
		return nil, errors.New("query is required")
	}
	if strings.ContainsAny(query, "\r\n") || strings.Contains(query, "##") {
		return nil, errors.New("query must be one line and must not contain ##")
	}
	for _, w := range strings.Fields(query) {
		if strings.HasPrefix(w, "--") {
			return nil, fmt.Errorf("query word %q starts with --; search for the words around it", w)
		}
	}
	if a.AllSess && a.Session != "" {
		return nil, errors.New("give session or all_sessions, not both")
	}
	caller := ""
	if c, ok := t.b.(callerPane); ok {
		caller = c.CallerPane()
	}
	agent := caller
	if agent == "" {
		agent = "none"
	}
	parts := []string{"search", "--agent", agent, "--json"}
	if a.AllSess {
		parts = append(parts, "--all-sessions")
	}
	if a.Session != "" {
		if !searchArgRe.MatchString(a.Session) {
			return nil, errors.New("session must be a session name")
		}
		parts = append(parts, "--session", a.Session)
	}
	if a.Pane != "" {
		pane := a.Pane
		if snap, err := t.b.Snapshot(ctx); err == nil {
			if p, err := resolvePane(snap, a.Pane); err == nil {
				pane = p.ID
			}
		}
		if !searchArgRe.MatchString(pane) {
			return nil, errors.New("pane must be a pane id or given-name")
		}
		parts = append(parts, "--pane", pane)
	}
	if a.Regex {
		parts = append(parts, "--regex")
	}
	parts = append(parts, query)
	resp, err := t.b.RyshCommand(ctx, caller, strings.Join(parts, " "))
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		text := resp.Error
		if text == "" {
			text = strings.TrimSpace(resp.Output)
		}
		return nil, errors.New(text)
	}
	var res chatsearch.Result
	if err := json.Unmarshal([]byte(strings.TrimSpace(resp.Output)), &res); err != nil {
		return nil, fmt.Errorf("the session's search answer was not JSON: %v", err)
	}
	return res, nil
}

// --- board and channels ------------------------------------------------------------

type mcpPost struct {
	Pane    string `json:"pane"`
	Persona string `json:"persona,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Text    string `json:"text"`
	TS      int64  `json:"ts"`
}

func toMCPPost(p *msg.MsgBoardPost) *mcpPost {
	if p == nil {
		return nil
	}
	return &mcpPost{Pane: p.PaneID, Persona: p.Persona, Kind: p.Kind, Text: p.Text, TS: p.TS}
}

func (t *Tools) readBoard(ctx context.Context, a sessionToolArgs) (any, error) {
	reply, err := t.b.Board(ctx, a.Board, clampInt(a.Limit, mcpBoardDefault, mcpBoardMax))
	if errors.Is(err, board.ErrNoRecorder) {
		return nil, errors.New("the board recorder did not answer — this is not an empty board")
	}
	if err != nil {
		return nil, err
	}
	type thread struct {
		Thread  string     `json:"thread"`
		Root    *mcpPost   `json:"root,omitempty"`
		Replies []*mcpPost `json:"replies,omitempty"`
	}
	threads := make([]thread, 0, len(reply.Threads))
	for _, th := range reply.Threads {
		out := thread{Thread: th.Key, Root: toMCPPost(th.Root)}
		for _, r := range th.Replies {
			out.Replies = append(out.Replies, toMCPPost(r))
		}
		threads = append(threads, out)
	}
	return map[string]any{"threads": threads, "withheld": reply.Withheld, "total_threads": reply.Stats.Threads}, nil
}

func (t *Tools) listChannels(ctx context.Context) (any, error) {
	hs, err := t.b.Humanoids(ctx)
	if err != nil {
		return nil, err
	}
	type channel struct {
		Type       string `json:"type"`
		Connected  bool   `json:"connected"`
		Governance string `json:"governance"`
		Details    string `json:"details,omitempty"`
		Error      string `json:"error,omitempty"`
	}
	type humanoid struct {
		Name     string    `json:"name"`
		Active   bool      `json:"active"`
		Channels []channel `json:"channels"`
	}
	out := make([]humanoid, 0, len(hs))
	for _, h := range hs {
		hh := humanoid{Name: h.Name, Active: h.Active, Channels: []channel{}}
		for _, c := range h.Channels {
			gov := c.Governance
			if gov == "" {
				gov = "ai"
			}
			hh.Channels = append(hh.Channels, channel{Type: c.Type, Connected: c.Connected, Governance: gov, Details: c.Details, Error: c.Error})
		}
		sort.Slice(hh.Channels, func(i, j int) bool { return hh.Channels[i].Type < hh.Channels[j].Type })
		out = append(out, hh)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return map[string]any{"humanoids": out}, nil
}

// --- wait ------------------------------------------------------------------------------

func (t *Tools) waitForPaneState(ctx context.Context, a sessionToolArgs) (any, error) {
	want := a.State
	if want != stateIdle && want != stateNeedsYou && want != stateExited {
		return nil, fmt.Errorf("state must be idle, needs-you or exited")
	}
	timeout := mcpWaitDefault
	if a.Timeout != nil {
		timeout = time.Duration(*a.Timeout * float64(time.Second))
		if timeout < 0 {
			timeout = 0
		}
		if timeout > WaitMax {
			timeout = WaitMax
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()

	snap, err := t.b.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	p, err := resolvePane(snap, a.Pane)
	if err != nil {
		return nil, err
	}
	result := func(state, reason string, reached bool) any {
		r := map[string]any{"pane": p.ID, "state": state, "reached": reached, "waited_ms": time.Since(start).Milliseconds()}
		if reason != "" {
			r["reason"] = reason
		}
		return r
	}

	var exits <-chan msg.MsgPaneProcess
	if want == stateExited {
		if p.Program == "" {
			return result(stateExited, "no foreground program", true), nil
		}
		ch, stop, err := t.b.WatchProcess(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		defer stop()
		exits = ch
	}

	program := p.Program
	tick := time.NewTicker(t.Poll)
	defer tick.Stop()
	for {
		// Check now, then on every tick or event.
		snap, err := t.b.Snapshot(ctx)
		if err == nil {
			cur, rerr := resolvePane(snap, p.ID)
			if rerr != nil {
				return result(stateExited, "pane closed", want == stateExited), nil
			}
			if want == stateExited && program != "" && cur.Program == "" {
				return result(stateExited, "", true), nil
			}
			st, why := t.classify(ctx, cur)
			if st == want {
				return result(st, why, true), nil
			}
			if ctx.Err() != nil {
				return result(st, why, false), nil
			}
		}
		select {
		case <-ctx.Done():
			snap, err := t.b.Snapshot(context.Background())
			if err == nil {
				if cur, rerr := resolvePane(snap, p.ID); rerr == nil {
					st, why := t.classify(context.Background(), cur)
					return result(st, why, st == want), nil
				}
			}
			return result("unknown", "timed out", false), nil
		case ev := <-exits:
			if ev.Event == "exit" {
				return result(stateExited, "", true), nil
			}
		case <-tick.C:
		}
	}
}

// --- writes ----------------------------------------------------------------------------

// gate asks the daemon before any write. A refusal, or no answer at all, stops
// the call: the daemon is the one that holds the policy.
func (t *Tools) gate(ctx context.Context, tool string, raw json.RawMessage, target, shell string) error {
	return t.gateWait(ctx, tool, raw, target, shell, false)
}

// gateWait is gate that, with wait, lets a held write wait for the human in
// the session. An approval runs only the call it names: the daemon answers
// with the digest of the call it showed, and anything else is refused (AW-2).
func (t *Tools) gateWait(ctx context.Context, tool string, raw json.RawMessage, target, shell string, wait bool) error {
	want := msg.MCPGateDigest(tool, target, raw, shell)
	if wait && want == "" {
		return errors.New("the call's arguments are not JSON, so no approval can name it; refusing")
	}
	resp, err := t.b.Gate(ctx, &msg.MsgCLIMCPGate{Tool: tool, Args: raw, Target: target, ShellCommand: shell, Caller: t.caller, WaitApproval: wait})
	if err == nil && resp.OK && wait {
		if resp.Output != want {
			return errors.New("the session's approval names a different call, not the write sent; refusing")
		}
	}
	if err != nil {
		return fmt.Errorf("the session did not answer its policy gate (%v); refusing — a daemon older than design 067 cannot take MCP writes", err)
	}
	if !resp.OK {
		if resp.Error == "" {
			return errors.New("refused by the session's policy gate")
		}
		return errors.New(resp.Error)
	}
	return nil
}

func (t *Tools) sendInput(ctx context.Context, raw json.RawMessage, a sessionToolArgs) (any, error) {
	if strings.TrimSpace(a.Input) == "" {
		return nil, errors.New("input is required")
	}
	mode := a.Mode
	if mode == "" {
		mode = "shell"
	}
	if mode != "shell" && mode != "prompt" {
		return nil, errors.New("mode must be shell or prompt")
	}
	snap, err := t.b.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	p, err := resolvePane(snap, a.Pane)
	if err != nil {
		return nil, err
	}
	if err := refuseApprovalPane(p); err != nil {
		return nil, err
	}
	shell := ""
	if mode == "shell" {
		shell = a.Input
	}
	if err := t.gateWait(ctx, "send_input", raw, p.ID, shell, a.WaitApproval); err != nil {
		return nil, err
	}
	if err := t.b.SendInput(ctx, p.ID, a.Input, mode); err != nil {
		return nil, err
	}
	return map[string]any{"sent": true, "pane": p.ID, "mode": mode}, nil
}

func (t *Tools) boardPost(ctx context.Context, raw json.RawMessage, a sessionToolArgs) (any, error) {
	if strings.TrimSpace(a.AsPane) == "" {
		return nil, errors.New("as_pane is required: a board post names its poster")
	}
	if strings.TrimSpace(a.Text) == "" {
		return nil, errors.New("text is required")
	}
	if err := t.gate(ctx, "board_post", raw, a.AsPane, ""); err != nil {
		return nil, err
	}
	resp, err := t.b.BoardPost(ctx, a.AsPane, a.Text, a.Thread, a.Board)
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, errors.New(resp.Error)
	}
	return map[string]any{"posted": true, "thread": resp.ID, "output": strings.TrimSpace(resp.Output)}, nil
}

func (t *Tools) channelSend(ctx context.Context, raw json.RawMessage, a sessionToolArgs) (any, error) {
	for k, v := range map[string]string{"humanoid": a.Humanoid, "channel": a.Channel, "to": a.To, "text": a.Text} {
		if strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("%s is required", k)
		}
	}
	if err := t.gate(ctx, "channel_send", raw, a.Humanoid+"/"+a.Channel, ""); err != nil {
		return nil, err
	}
	reply, err := t.b.ChannelSend(ctx, a.Humanoid, &msg.MsgHumanoidMCPSend{
		ChannelType: a.Channel, RecipientID: a.To, Content: a.Text, ThreadID: a.Thread,
	})
	if err != nil {
		return nil, err
	}
	if reply.Error != "" {
		return nil, errors.New(reply.Error)
	}
	out := map[string]any{"outcome": reply.Outcome, "governance": reply.Governance}
	if reply.Outcome == "drafted" {
		out["queued"] = reply.Queued
		out["note"] = "human-governed channel: nothing was sent; the owner approves the draft in the humanoid's pane"
	}
	return out, nil
}

var agentNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// startPane builds one ## command and runs it through the same table `rysh
// exec` reaches. Free text is refused when it could change what that command
// line means: no newlines, no "##".
func (t *Tools) startPane(ctx context.Context, raw json.RawMessage, a sessionToolArgs) (any, error) {
	prompt := strings.TrimSpace(a.Prompt)
	if strings.ContainsAny(prompt, "\r\n") || strings.Contains(prompt, "##") {
		return nil, errors.New("prompt must be one line and must not contain ##")
	}
	var command string
	switch a.Kind {
	case "shell":
		command = "pane new"
	case "claude":
		command = strings.TrimSpace("pane new --claude " + prompt)
	case "agent":
		if !agentNameRe.MatchString(a.Agent) {
			return nil, errors.New("agent must be a name from .rysh/agents (letters, digits, . _ -)")
		}
		command = strings.TrimSpace("agent spawn " + a.Agent + " " + prompt)
	default:
		return nil, errors.New("kind must be shell, claude or agent")
	}
	near := ""
	if strings.TrimSpace(a.NearPane) != "" {
		snap, err := t.b.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		p, err := resolvePane(snap, a.NearPane)
		if err != nil {
			return nil, err
		}
		near = p.ID
	}
	if err := t.gate(ctx, "start_pane", raw, near, ""); err != nil {
		return nil, err
	}
	resp, err := t.b.RyshCommand(ctx, near, command)
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		msgText := resp.Error
		if msgText == "" {
			msgText = strings.TrimSpace(resp.Output)
		}
		return nil, errors.New(msgText)
	}
	return map[string]any{"started": true, "id": resp.ID, "output": strings.TrimSpace(resp.Output)}, nil
}

// The keys stop_pane writes: Esc is what ##ansa interrupt sends an agent CLI.
var (
	keyEsc   = []byte{0x1b}
	keyCtrlC = []byte{0x03}
)

// stopPane interrupts a pane's current work, after the gate. Only the kinds
// whose stop key is known are taken: a humanoid or a rysh agent pane has no
// terminal turn to end.
func (t *Tools) stopPane(ctx context.Context, raw json.RawMessage, a sessionToolArgs) (any, error) {
	snap, err := t.b.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	p, err := resolvePane(snap, a.Pane)
	if err != nil {
		return nil, err
	}
	if err := refuseApprovalPane(p); err != nil {
		return nil, err
	}
	key, name := keyCtrlC, "ctrl-c"
	switch kind := paneKind(p); {
	case agentCLIs[kind]:
		key, name = keyEsc, "esc"
	case kind == "shell" || kind == "program":
	default:
		return nil, fmt.Errorf("stop_pane takes an agent CLI, shell or program pane; %s is a %s pane", p.ID, kind)
	}
	if err := t.gateWait(ctx, "stop_pane", raw, p.ID, "", a.WaitApproval); err != nil {
		return nil, err
	}
	if err := t.b.InterruptPane(ctx, p.ID, key); err != nil {
		return nil, err
	}
	return map[string]any{"stopped": true, "pane": p.ID, "key": name}, nil
}

// metaPaneArchived is the daemon's archived mark (actors.metaPaneArchived).
const metaPaneArchived = "pane.archived"

// archivePane runs the pane's own ##pane archive / unarchive, after the gate.
func (t *Tools) archivePane(ctx context.Context, tool string, raw json.RawMessage, a sessionToolArgs) (any, error) {
	snap, err := t.b.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	p, err := resolvePane(snap, a.Pane)
	if err != nil {
		return nil, err
	}
	if err := t.gate(ctx, tool, raw, p.ID, ""); err != nil {
		return nil, err
	}
	verb := strings.TrimSuffix(tool, "_pane")
	resp, err := t.b.RyshCommand(ctx, p.ID, "pane "+verb+" --pane "+p.ID+" --json")
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		msgText := resp.Error
		if msgText == "" {
			msgText = strings.TrimSpace(resp.Output)
		}
		return nil, errors.New(msgText)
	}
	var out any
	if json.Unmarshal([]byte(strings.TrimSpace(resp.Output)), &out) != nil {
		out = map[string]any{"id": p.ID, "output": strings.TrimSpace(resp.Output)}
	}
	return out, nil
}

// --- live backend ------------------------------------------------------------------
