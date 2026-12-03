// SPDX-License-Identifier: Apache-2.0

package main

// `rysh mcp serve`: the stdio side and the live session backend. The tools
// themselves live in internal/mcpserve (design 067).

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/actors"
	"github.com/rysh-ai/rysh-cli-code/internal/board"
	"github.com/rysh-ai/rysh-cli-code/internal/cli"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/llms"
	"github.com/rysh-ai/rysh-cli-code/internal/mcpserve"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
	"github.com/rysh-ai/rysh-cli-code/internal/timeline"
)

type liveSession struct {
	store *session.Store
	name  string
	// ryshDir is the session's .rysh directory (the model catalogue).
	ryshDir string
	// self is the pane this server's agent runs in (mcpSelfPane), or "".
	self string
}

func (s liveSession) Snapshot(context.Context) (*domain.WorkspaceSnapshot, error) {
	return cli.Snapshot(s.store, s.name)
}
func (s liveSession) PaneOutput(_ context.Context, id string) (*domain.PaneSnapshot, error) {
	return cli.PaneOutput(s.store, s.name, id)
}
func (s liveSession) PaneScreen(_ context.Context, id string) (*msg.MsgPaneVTReply, error) {
	return cli.PaneScreen(s.store, s.name, id)
}
func (s liveSession) Board(_ context.Context, boardID string, limit int) (*board.QueryReply, error) {
	return cli.BoardTail(s.store, s.name, boardID, board.Query{Limit: limit})
}
func (s liveSession) Humanoids(context.Context) ([]msg.HumanoidInfo, error) {
	return cli.Humanoids(s.store, s.name)
}
func (s liveSession) WatchProcess(_ context.Context, id string) (<-chan msg.MsgPaneProcess, func(), error) {
	return cli.WatchPaneProcess(s.store, s.name, id)
}
func (s liveSession) Gate(_ context.Context, req *msg.MsgCLIMCPGate) (*msg.MsgCLIResponse, error) {
	return cli.MCPGate(s.store, s.name, req)
}
func (s liveSession) Redact(_ context.Context, text string) (string, error) {
	return cli.MCPRedact(s.store, s.name, text)
}

// BrowserAction drives the bound pane's browser (mcpserve browser tools,
// design 120 B-3). mcpserve only ever passes CallerPane here.
func (s liveSession) BrowserAction(_ context.Context, paneID, action string, params json.RawMessage) (*msg.MsgBrowserActionResponse, error) {
	return cli.BrowserAction(s.store, s.name, paneID, action, params)
}

// CallerPane is the pane search_chats is scoped to (mcpserve callerPane).
func (s liveSession) CallerPane() string { return s.self }

func (s liveSession) SendInput(_ context.Context, id, text, mode string) error {
	return cli.SendPaneInput(s.store, s.name, id, text, mode)
}
func (s liveSession) InterruptPane(_ context.Context, id string, key []byte) error {
	return cli.InterruptPane(s.store, s.name, id, key)
}
func (s liveSession) BoardPost(_ context.Context, as, text, thread, boardID string) (*msg.MsgCLIResponse, error) {
	return cli.BoardPost(s.store, s.name, as, "", thread, boardID, text)
}
func (s liveSession) ChannelSend(_ context.Context, humanoid string, req *msg.MsgHumanoidMCPSend) (*msg.MsgHumanoidMCPSendReply, error) {
	return cli.HumanoidMCPSend(s.store, s.name, humanoid, req)
}

func (s liveSession) Models(context.Context) ([]mcpserve.Model, error) {
	providers, byProvider, err := llms.NewStore(s.ryshDir).List()
	if err != nil {
		return nil, err
	}
	out := []mcpserve.Model{}
	for _, p := range providers {
		for _, m := range byProvider[p] {
			out = append(out, mcpserve.Model{Ref: p + "/" + m.Name, Model: m.Model, Description: m.Description,
				Effort: m.Effort, Enabled: !m.Disabled, Runnable: m.Executable()})
		}
	}
	return out, nil
}

// Transcript reads the claude transcript on this machine, the same file and
// bounded summaries ##pane timeline shows (tool results are never carried).
func (s liveSession) Transcript(_ context.Context, sessionID string) ([]timeline.Event, error) {
	path := actors.ClaudeTranscriptPath(sessionID)
	if path == "" {
		return nil, errors.New("no transcript for this pane on this machine")
	}
	return timeline.ReadClaudeSession(path, timeline.Options{})
}

// RyshCommand runs an agent's ## command. It is quiet (no echo into the
// pane's shell view, no history) only on the agent's own pane; on any other
// pane, or with no pane named, it is echoed and recorded in that pane's
// histories as if typed, so that pane's owner sees what the agent did
// (security-lead, v0.2.16 landing read).
func (s liveSession) RyshCommand(_ context.Context, id, command string) (*msg.MsgCLIResponse, error) {
	if s.self != "" && id == s.self {
		return mcpRyshQuiet(s, id, command)
	}
	return mcpRyshLoud(s, id, command)
}

// The two daemon calls RyshCommand chooses between (a test seam).
var (
	mcpRyshQuiet = func(s liveSession, id, command string) (*msg.MsgCLIResponse, error) {
		return cli.RyshCommandQuiet(s.store, s.name, "", id, command)
	}
	mcpRyshLoud = func(s liveSession, id, command string) (*msg.MsgCLIResponse, error) {
		return cli.RyshCommandResult(s.store, s.name, "", id, command)
	}
)

// mcpSelfPane is the pane the MCP server was started from: $RYSH_PANE, when
// $RYSH_SESSION is unset or names the session it serves (as execTarget).
func mcpSelfPane(envPane, envSession, sess string) string {
	envPane, envSession = strings.TrimSpace(envPane), strings.TrimSpace(envSession)
	if envPane == "" || (envSession != "" && envSession != sess) {
		return ""
	}
	return envPane
}

// runMCPCmd implements `rysh mcp serve [--session <name>] [--allow-write]
// [--http [--listen 127.0.0.1:<port>] [--webhook <url>]... [--rotate-token]]`
// and `rysh mcp headers`. On stdio, stdout is the protocol: nothing else may
// be printed there.
func runMCPCmd(cfg config.Config, args []string) error {
	rest := args[1:]
	usage := errors.New(progname.Rewrite("usage: rysh mcp serve [--session <name>] [--allow-write] [--http [--listen 127.0.0.1:<port>] [--webhook <url>]... [--rotate-token]]\n       rysh mcp headers [--session <name>]"))
	if len(rest) > 0 && rest[0] == "headers" {
		return runMCPHeaders(cfg, rest[1:])
	}
	if len(rest) == 0 || rest[0] != "serve" {
		return usage
	}
	rest = rest[1:]
	rest, sess := extractStringFlag(rest, "--session")
	rest, allowWrite := extractBoolFlag(rest, "--allow-write")
	rest, useHTTP := extractBoolFlag(rest, "--http")
	rest, rotate := extractBoolFlag(rest, "--rotate-token")
	rest, listen := extractStringFlag(rest, "--listen")
	var webhooks []string
	for {
		var u string
		rest, u = extractStringFlag(rest, "--webhook")
		if u == "" {
			break
		}
		webhooks = append(webhooks, u)
	}
	if len(rest) != 0 || (!useHTTP && (rotate || listen != "" || len(webhooks) > 0)) {
		return usage
	}
	if sess == "" {
		sess = cfg.SessionName
	}
	store, err := session.NewStore(cfg)
	if err != nil {
		return err
	}
	self := mcpSelfPane(os.Getenv("RYSH_PANE"), os.Getenv("RYSH_SESSION"), sess)
	tools := newMCPTools(liveSession{store: store, name: sess, self: self, ryshDir: cfg.RyshDir}, allowWrite, useHTTP)
	srv := stdioMCPServer{
		name:        "rysh",
		tools:       func() any { return tools.Specs() },
		call:        tools.Call,
		callTimeout: mcpserve.WaitMax + 30*time.Second,
	}
	if useHTTP {
		if listen == "" {
			listen = "127.0.0.1:0"
		}
		srv.versions = mcpHTTPProtocolVersions
		return serveMCPHTTP(cfg, sess, listen, rotate, webhooks, srv, tools)
	}
	return serveStdioMCP(os.Stdin, os.Stdout, srv)
}

// newMCPTools builds the server's tools. Over --http there are no browser
// tools: that server answers any local client holding the session's bearer
// token, not only the agent of the pane it is bound to (design 120 B-3); for
// the same reason its writes are audited as caller mcp-http (AU-2).
func newMCPTools(b mcpserve.Backend, allowWrite, useHTTP bool) *mcpserve.Tools {
	t := mcpserve.New(b, allowWrite).WithApprovalWait()
	if useHTTP {
		t.WithoutBrowserTools().WithCaller("mcp-http")
	}
	return t
}
