// SPDX-License-Identifier: Apache-2.0

package main

// agent_api.go — SC-C3: hands the daemon the tool set the hosted agent API
// runs (internal/actors/agent_api.go). The tools are `rysh mcp serve`'s
// (internal/mcpserve) over this session, with writes enabled and every
// write's gate answered by the runner (caller "api:<app>", approvals, audit).
// Off unless upstream.agent_api is read or steer.

import (
	"context"

	"github.com/rysh-ai/rysh-cli-code/internal/actors"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/mcpserve"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// agentAPISession is the live session with the hosted agent API's gate.
type agentAPISession struct {
	liveSession
	gate actors.AgentAPIGate
}

func (s agentAPISession) Gate(ctx context.Context, req *msg.MsgCLIMCPGate) (*msg.MsgCLIResponse, error) {
	return s.gate(ctx, req)
}

// wireAgentAPITools registers the tool set for the daemon of sessionName.
func wireAgentAPITools(cfg config.Config, sessionName string) {
	if config.AgentAPILevel(cfg.Upstream.AgentAPI) == "" {
		return
	}
	store, err := session.NewStore(cfg)
	if err != nil {
		return
	}
	actors.SetAgentAPITools(func(gate actors.AgentAPIGate) actors.AgentAPIToolSet {
		return mcpserve.New(agentAPISession{liveSession: liveSession{store: store, name: sessionName, ryshDir: cfg.RyshDir}, gate: gate}, true)
	})
}
