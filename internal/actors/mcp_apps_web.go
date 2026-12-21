// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/rysh-ai/rysh-cli-code/internal/mcp"
)

// MCP-APPS: the embedded web server's MCP Apps backend (web.Server.SetMCPApps).
// It runs on the HTTP goroutine: mcp.Manager is safe for concurrent use, and
// the manager is fixed when the workspace starts. For "open" target is the
// server; for "call" it is the app id the open returned.

func (w *WorkspaceActor) webMCPApps() func(ctx context.Context, op, target, tool string, args json.RawMessage) (any, string, string) {
	var mgr *mcp.Manager
	if w.agSetup != nil {
		mgr = w.agSetup.MCP
	}
	return func(ctx context.Context, op, target, tool string, args json.RawMessage) (any, string, string) {
		return mcpAppOp(ctx, mgr, op, target, tool, args)
	}
}

func mcpAppOp(ctx context.Context, mgr *mcp.Manager, op, target, tool string, args json.RawMessage) (any, string, string) {
	if mgr == nil {
		return nil, "disabled", "MCP is unavailable (agentic mode disabled?)"
	}
	var (
		v   any
		err error
	)
	switch op {
	case "list":
		return map[string]any{"apps": mgr.Apps()}, "", ""
	case "open":
		v, err = mgr.OpenApp(ctx, target, tool, args)
	case "call":
		var res json.RawMessage
		res, err = mgr.CallAppTool(ctx, target, tool, args)
		v = map[string]any{"result": res}
	default:
		return nil, "io_error", "unknown op: " + op
	}
	switch {
	case err == nil:
		return v, "", ""
	case errors.Is(err, mcp.ErrAppNotFound):
		return nil, "not_found", err.Error()
	case errors.Is(err, mcp.ErrAppRefused):
		return nil, "refused", err.Error()
	default:
		return nil, "io_error", err.Error()
	}
}
