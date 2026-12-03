// SPDX-License-Identifier: Apache-2.0

// Package acp is rysh's own Agent Client Protocol client (T3-1): it runs any
// agent that speaks ACP v1 (agentclientprotocol.com/protocol/v1) in a pane,
// over the agent's stdio, as newline-delimited JSON-RPC 2.0.
//
// It is deliberately the narrow client:
//
//   - it advertises no file system and no terminal capability, so the agent
//     gets no file or command access THROUGH rysh; an agent that asks anyway
//     is answered "method not found" (-32601);
//   - every session/request_permission is asked in the pane, and anything but
//     a clear choice is a reject (or "cancelled" when no reject is offered);
//     there is no auto-approve mode;
//   - authenticate is sent only when the user types /auth <method>;
//   - agent text reaches the pane without control bytes, escape sequences or
//     bidi controls, so an agent cannot write the clipboard, retitle or clear
//     the terminal, or make a permission title read in another order.
//
// None of this confines the agent: it is its own process, running as the
// user, and its tools touch files and run commands by themselves. Its
// permission requests are a courtesy it chooses to make, not a boundary.
//
// The outside world is a Config: the agent's two streams, the user's lines and
// interrupts as channels, and the pane as a writer. cmd/rysh's `rysh acp`
// wires a real process to it; tests wire an in-process fake agent.
package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
)

// ProtocolVersion is the ACP major version this client speaks.
const ProtocolVersion = 1

// maxLine bounds one message from the agent; a longer line ends the session
// rather than growing without limit.
const maxLine = 16 << 20

// JSON-RPC error codes from the ACP spec (protocol/v1/error).
const (
	codeMethodNotFound = -32601
	codeAuthRequired   = -32000
)

// Config is the outside world of one client run.
type Config struct {
	AgentIn  io.Writer // the agent's stdin; closed by Run when it is an io.Closer
	AgentOut io.Reader // the agent's stdout
	// User is the lines the user types; closed means end of input (Ctrl-D).
	User <-chan string
	// Interrupt is Ctrl-C: it cancels a running turn.
	Interrupt <-chan struct{}
	Out       io.Writer // the pane
	Cwd       string    // absolute; the session's working directory
	// ClientVersion is rysh's version, sent as clientInfo.version.
	ClientVersion string
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("%s (%d)", e.Message, e.Code) }

type authMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Type        string `json:"type"`
}

// errQuit ends Run cleanly (the user typed /quit or closed their input).
var errQuit = errors.New("quit")

type client struct {
	cfg      Config
	nextID   int
	incoming chan message
	readErr  error         // set before incoming is closed
	done     chan struct{} // closed when Run returns: the reader stops handing on

	sessionID   string
	authMethods []authMethod
	tools       map[string]string // toolCallId -> title
	inTurn      bool
	cancelSent  bool
	lineStart   bool
	userClosed  bool
}

// Run connects to the agent, opens one session in cfg.Cwd and runs turns until
// the user quits, the agent goes away or ctx ends. It returns nil on a quit.
func Run(ctx context.Context, cfg Config) error {
	c := &client{cfg: cfg, incoming: make(chan message), done: make(chan struct{}), tools: map[string]string{}, lineStart: true}
	defer close(c.done)
	if cl, ok := cfg.AgentIn.(io.Closer); ok {
		defer cl.Close()
	}
	go c.readLoop()

	res, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		"clientInfo": map[string]any{"name": "rysh", "title": "rysh", "version": cfg.ClientVersion},
	})
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	var init struct {
		ProtocolVersion int          `json:"protocolVersion"`
		AuthMethods     []authMethod `json:"authMethods"`
		AgentInfo       struct {
			Name    string `json:"name"`
			Title   string `json:"title"`
			Version string `json:"version"`
		} `json:"agentInfo"`
	}
	if err := json.Unmarshal(res, &init); err != nil {
		return fmt.Errorf("initialize: an answer rysh does not read: %v", err)
	}
	if init.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("the agent speaks ACP %d; rysh speaks ACP %d", init.ProtocolVersion, ProtocolVersion)
	}
	c.authMethods = init.AuthMethods
	name := init.AgentInfo.Title
	if name == "" {
		name = init.AgentInfo.Name
	}
	if name != "" {
		c.say("connected to " + clean(strings.TrimSpace(name+" "+init.AgentInfo.Version)))
	}

	if err := c.openSession(ctx); err != nil {
		if errors.Is(err, errQuit) {
			return nil
		}
		return err
	}
	c.say("session ready; type a prompt (/cancel stops a turn, /quit or Ctrl-D leaves)")
	for {
		c.promptMark()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case line, ok := <-c.cfg.User:
			if !ok {
				return nil
			}
			switch strings.TrimSpace(line) {
			case "":
				continue
			case "/quit":
				return nil
			case "/cancel":
				c.say("no turn is running")
				continue
			}
			if err := c.turn(ctx, line); err != nil {
				return err
			}
		case <-c.cfg.Interrupt:
			c.say("no turn is running; /quit or Ctrl-D leaves")
		case m, ok := <-c.incoming:
			if !ok {
				return c.gone("")
			}
			c.handle(ctx, m)
		}
	}
}

// openSession sends session/new, and on auth_required lists the agent's
// methods and waits for the user to pick one with /auth.
func (c *client) openSession(ctx context.Context) error {
	for {
		res, err := c.call(ctx, "session/new", map[string]any{"cwd": c.cfg.Cwd, "mcpServers": []any{}})
		if err == nil {
			var s struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(res, &s) != nil || s.SessionID == "" {
				return errors.New("session/new: the agent returned no session id")
			}
			c.sessionID = s.SessionID
			return nil
		}
		var re *rpcError
		if !errors.As(err, &re) || re.Code != codeAuthRequired {
			return fmt.Errorf("session/new: %w", err)
		}
		if err := c.signIn(ctx); err != nil {
			return err
		}
	}
}

// signIn returns once an /auth the user typed succeeded.
func (c *client) signIn(ctx context.Context) error {
	c.say("the agent asks you to sign in. Its methods:")
	for _, m := range c.authMethods {
		line := "  " + clean(m.ID) + "  " + clean(m.Name)
		if m.Description != "" {
			line += " — " + clean(m.Description)
		}
		if m.Type == "terminal" {
			line += " (runs in a terminal: use the agent's own login command)"
		}
		c.line(line)
	}
	c.say("type /auth <method> to sign in that way, or sign in with the agent's own login command and start ##acp again; /quit leaves")
	for {
		c.promptMark()
		var line string
		select {
		case <-ctx.Done():
			return ctx.Err()
		case l, ok := <-c.cfg.User:
			if !ok {
				return errQuit
			}
			line = strings.TrimSpace(l)
		case m, ok := <-c.incoming:
			if !ok {
				return c.gone("")
			}
			c.handle(ctx, m)
			continue
		case <-c.cfg.Interrupt:
			continue
		}
		if line == "/quit" {
			return errQuit
		}
		id, ok := strings.CutPrefix(line, "/auth ")
		if !ok {
			c.say("not signed in yet: /auth <method> or /quit")
			continue
		}
		id = strings.TrimSpace(id)
		var m *authMethod
		for i := range c.authMethods {
			if c.authMethods[i].ID == id {
				m = &c.authMethods[i]
			}
		}
		switch {
		case m == nil:
			c.say("the agent offers no method " + strconv.Quote(clean(id)))
			continue
		case m.Type == "terminal":
			// The spec forbids authenticate for a terminal method.
			c.say("that method runs in a terminal; use the agent's own login command, then start ##acp again")
			continue
		}
		if _, err := c.call(ctx, "authenticate", map[string]any{"methodId": id}); err != nil {
			var re *rpcError
			if errors.As(err, &re) {
				c.say("sign-in failed: " + clean(re.Message))
				continue
			}
			return err
		}
		return nil
	}
}

// turn sends one prompt and renders the agent's updates until it answers.
func (c *client) turn(ctx context.Context, text string) error {
	c.inTurn, c.cancelSent = true, false
	defer func() { c.inTurn = false }()
	res, err := c.call(ctx, "session/prompt", map[string]any{
		"sessionId": c.sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": text}},
	})
	if err != nil {
		var re *rpcError
		if errors.As(err, &re) {
			c.say("the turn failed: " + clean(re.Message))
			return nil
		}
		return err
	}
	var r struct {
		StopReason string `json:"stopReason"`
	}
	_ = json.Unmarshal(res, &r)
	switch r.StopReason {
	case "end_turn", "":
		c.endLine()
	case "cancelled":
		c.say("turn cancelled")
	default:
		c.say("turn ended: " + clean(r.StopReason))
	}
	return nil
}

// call sends a request and handles everything else that arrives until its
// answer does: updates, the agent's own requests, Ctrl-C and, during a turn,
// /cancel.
func (c *client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID
	c.nextID++
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, c.gone(method)
	}
	want := strconv.Itoa(id)
	for {
		var user <-chan string
		if c.inTurn && !c.userClosed {
			user = c.cfg.User
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case m, ok := <-c.incoming:
			if !ok {
				return nil, c.gone(method)
			}
			if m.Method == "" {
				if string(m.ID) != want {
					continue // an answer to nothing we are waiting for
				}
				if m.Error != nil {
					return nil, m.Error
				}
				return m.Result, nil
			}
			c.handle(ctx, m)
		case <-c.cfg.Interrupt:
			c.cancel()
		case line, ok := <-user:
			if !ok {
				c.userClosed = true
				continue
			}
			switch strings.TrimSpace(line) {
			case "/cancel":
				c.cancel()
			case "":
			default:
				c.say("the agent is working; /cancel stops this turn")
			}
		}
	}
}

// cancel sends session/cancel once per turn.
func (c *client) cancel() {
	if !c.inTurn || c.sessionID == "" {
		return
	}
	if !c.cancelSent {
		c.cancelSent = true
		_ = c.send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": c.sessionID}})
		c.say("cancelling the turn")
	}
}

// handle is one notification or request from the agent.
func (c *client) handle(ctx context.Context, m message) {
	isRequest := len(m.ID) > 0
	switch {
	case m.Method == "session/update" && !isRequest:
		c.render(m.Params)
	case m.Method == "session/request_permission" && isRequest:
		c.askPermission(ctx, m)
	case isRequest:
		// fs/*, terminal/* and anything else: not offered (see the package doc).
		_ = c.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{
			"code": codeMethodNotFound, "message": "rysh's ACP client does not offer " + m.Method}})
	}
}

type permOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// askPermission asks the user in the pane. Only a valid number or option id
// selects an option; anything else rejects, and with no reject on offer the
// answer is "cancelled" — never an allow.
func (c *client) askPermission(ctx context.Context, m message) {
	var p struct {
		ToolCall struct {
			ToolCallID string `json:"toolCallId"`
			Title      string `json:"title"`
			Kind       string `json:"kind"`
		} `json:"toolCall"`
		Options []permOption `json:"options"`
	}
	_ = json.Unmarshal(m.Params, &p)
	title := p.ToolCall.Title
	if title == "" {
		title = c.tools[p.ToolCall.ToolCallID]
	}
	if title == "" {
		title = p.ToolCall.ToolCallID
	}
	what := clean(title)
	if p.ToolCall.Kind != "" {
		what += " (" + clean(p.ToolCall.Kind) + ")"
	}
	c.say("the agent asks to run: " + what)
	for i, o := range p.Options {
		c.line(fmt.Sprintf("  %d) %s", i+1, clean(o.Name)))
	}
	c.line(fmt.Sprintf("  choose 1-%d; Enter or anything else = reject", len(p.Options)))
	c.promptMark()

	var choice *permOption
	var user <-chan string
	if !c.userClosed {
		user = c.cfg.User
	}
	select {
	case <-ctx.Done():
	case <-c.cfg.Interrupt:
		c.cancel()
		c.reply(m.ID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
		c.say("cancelled")
		return
	case line, ok := <-user:
		if !ok {
			c.userClosed = true
		}
		choice = pickOption(p.Options, strings.TrimSpace(line))
	}
	if choice == nil {
		for _, kind := range []string{"reject_once", "reject_always"} {
			for i := range p.Options {
				if choice == nil && p.Options[i].Kind == kind {
					choice = &p.Options[i]
				}
			}
		}
	}
	if choice == nil {
		c.reply(m.ID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
		c.say("answered: cancelled")
		return
	}
	c.reply(m.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": choice.OptionID}})
	c.say("answered: " + clean(choice.Name))
}

func pickOption(opts []permOption, typed string) *permOption {
	if typed == "" {
		return nil
	}
	if n, err := strconv.Atoi(typed); err == nil {
		if n >= 1 && n <= len(opts) {
			return &opts[n-1]
		}
		return nil
	}
	for i := range opts {
		if opts[i].OptionID == typed {
			return &opts[i]
		}
	}
	return nil
}

// render draws one session/update. Unknown variants are skipped.
func (c *client) render(params json.RawMessage) {
	var p struct {
		Update struct {
			SessionUpdate string          `json:"sessionUpdate"`
			Content       json.RawMessage `json:"content"`
			ToolCallID    string          `json:"toolCallId"`
			Title         *string         `json:"title"`
			Kind          string          `json:"kind"`
			Status        string          `json:"status"`
			Entries       []struct {
				Content string `json:"content"`
				Status  string `json:"status"`
			} `json:"entries"`
			CurrentModeID string `json:"currentModeId"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	u := p.Update
	switch u.SessionUpdate {
	case "agent_message_chunk":
		c.write(blockText(u.Content))
	case "tool_call":
		title := ""
		if u.Title != nil {
			title = *u.Title
		}
		c.tools[u.ToolCallID] = title
		status := u.Status
		if status == "" {
			status = "pending"
		}
		line := "[tool] " + clean(title)
		if u.Kind != "" {
			line += " (" + clean(u.Kind) + ")"
		}
		c.line(line + " " + clean(status))
	case "tool_call_update":
		if u.Title != nil {
			c.tools[u.ToolCallID] = *u.Title
		}
		if u.Status != "" {
			title := c.tools[u.ToolCallID]
			if title == "" {
				title = u.ToolCallID
			}
			c.line("[tool] " + clean(title) + " " + clean(u.Status))
		}
	case "plan":
		c.line("[plan]")
		for _, e := range u.Entries {
			mark := "[ ]"
			switch e.Status {
			case "completed":
				mark = "[x]"
			case "in_progress":
				mark = "[~]"
			}
			c.line("  " + mark + " " + clean(e.Content))
		}
	case "current_mode_update":
		c.line("[mode] " + clean(u.CurrentModeID))
	}
	// agent_thought_chunk, user_message_chunk (a replay) and the rest: not shown.
}

// blockText is a content block as pane text.
func blockText(raw json.RawMessage) string {
	var b struct {
		Type string `json:"type"`
		Text string `json:"text"`
		URI  string `json:"uri"`
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return ""
	}
	switch b.Type {
	case "text":
		return b.Text
	case "resource_link":
		return "[link " + b.Name + " " + b.URI + "]"
	case "":
		return ""
	}
	return "[" + b.Type + "]"
}

// readLoop turns the agent's stdout into messages. A line that is not JSON is
// skipped (an agent's stray log line), an over-long one ends the session.
func (c *client) readLoop() {
	defer close(c.incoming)
	r := bufio.NewReaderSize(c.cfg.AgentOut, 64<<10)
	for {
		line, err := readLine(r)
		if len(line) > 0 {
			var m message
			if json.Unmarshal(line, &m) == nil {
				select {
				case c.incoming <- m:
				case <-c.done:
					return
				}
			}
		}
		if err != nil {
			c.readErr = err
			return
		}
	}
}

func readLine(r *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		out = append(out, chunk...)
		if len(out) > maxLine {
			return nil, errors.New("the agent sent a message over 16 MiB")
		}
		if err != nil || !isPrefix {
			return out, err
		}
	}
}

func (c *client) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = c.cfg.AgentIn.Write(append(b, '\n'))
	return err
}

func (c *client) reply(id json.RawMessage, result any) {
	_ = c.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

// gone is the error for an agent that stopped answering.
func (c *client) gone(during string) error {
	why := "the agent exited"
	if c.readErr != nil && !errors.Is(c.readErr, io.EOF) {
		why += " (" + c.readErr.Error() + ")"
	}
	if during != "" {
		why += " during " + during
	}
	return errors.New(why)
}

// write is agent text: cleaned, no newline added.
func (c *client) write(s string) {
	s = clean(s)
	if s == "" {
		return
	}
	_, _ = io.WriteString(c.cfg.Out, s)
	c.lineStart = strings.HasSuffix(s, "\n")
}

// line is one line of rysh's own, on a line of its own.
func (c *client) line(s string) {
	c.endLine()
	_, _ = io.WriteString(c.cfg.Out, s+"\n")
	c.lineStart = true
}

func (c *client) say(s string) { c.line("[rysh acp] " + s) }

func (c *client) endLine() {
	if !c.lineStart {
		_, _ = io.WriteString(c.cfg.Out, "\n")
		c.lineStart = true
	}
}

func (c *client) promptMark() {
	c.endLine()
	_, _ = io.WriteString(c.cfg.Out, "> ")
	c.lineStart = false
}

// clean drops every escape sequence, control character (except newline and
// tab) and bidi control: agent text is data, never terminal commands, and
// reads in the order it was sent.
func clean(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == 0x1b: // ESC: skip the whole sequence
			i = skipEscape(rs, i)
		case r == 0x9b: // C1 CSI
			i = skipCSI(rs, i+1)
		case r == '\n', r == '\t':
			b.WriteRune(r)
		case r == unicode.ReplacementChar:
			// invalid bytes from the agent: dropped
		case unicode.Is(unicode.Bidi_Control, r):
			// bidi overrides and isolates would let an agent reorder how a
			// permission title reads (security-lead AC-2, ledger 1039)
		case unicode.IsControl(r): // C0, DEL, C1
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// skipEscape returns the index of the last rune of the escape sequence that
// starts at rs[i] (an ESC).
func skipEscape(rs []rune, i int) int {
	if i+1 >= len(rs) {
		return i
	}
	switch rs[i+1] {
	case '[':
		return skipCSI(rs, i+2)
	case ']', 'P', '_', '^', 'X': // OSC, DCS, APC, PM, SOS: up to BEL or ST
		for j := i + 2; j < len(rs); j++ {
			if rs[j] == 0x07 || rs[j] == 0x9c {
				return j
			}
			if rs[j] == 0x1b && j+1 < len(rs) && rs[j+1] == '\\' {
				return j + 1
			}
		}
		return len(rs) - 1
	}
	return i + 1 // a two-rune sequence
}

// skipCSI returns the index of a CSI's final rune (0x40-0x7E), starting at j.
func skipCSI(rs []rune, j int) int {
	for ; j < len(rs); j++ {
		if rs[j] >= 0x40 && rs[j] <= 0x7e {
			return j
		}
	}
	return len(rs) - 1
}

// Clean is clean for callers that show other agent output, such as its stderr.
func Clean(s string) string { return clean(s) }
