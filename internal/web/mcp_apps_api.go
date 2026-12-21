// SPDX-License-Identifier: Apache-2.0

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
)

// MCP-APPS (T3-REST G6): the desktop app's MCP Apps. The list is read-only;
// open and call run a server's tool, so they are control mode only. The
// backend (mcp.Manager, injected by the WorkspaceActor via SetMCPApps, since
// web cannot import actors) reads the app's ui:// document before it runs
// the tool. A call names the app id its open returned, so it reaches that
// app's own server's tools only (security-lead 16141 LOW-1).
//
//	GET  /api/control/mcp-apps       -> {apps:[{server,tool,description?,resource}]}
//	POST /api/control/mcp-apps/open  {server,tool,args?} -> {app,server,tool,resource,html,input,result}
//	POST /api/control/mcp-apps/call  {app,tool,args?} -> {result}

const (
	// mcpAppMaxBody bounds an open or call request.
	mcpAppMaxBody = 80 << 10
	// mcpAppMaxArgs bounds the arguments (mcp.appMaxArgs).
	mcpAppMaxArgs = 64 << 10
	// mcpAppTimeout bounds one open or call.
	mcpAppTimeout = 60 * time.Second
)

var (
	mcpServerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	mcpToolPattern   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]{0,127}$`)
	mcpAppIDPattern  = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// SetMCPApps injects the MCP Apps backend: op "list", "open" (target = the
// server) or "call" (target = the app id); it returns the reply value, or an error code + message ("" code = ok). Call
// before Start.
func (s *Server) SetMCPApps(fn func(ctx context.Context, op, target, tool string, args json.RawMessage) (any, string, string)) {
	s.mcpApps = fn
}

func (s *Server) handleMCPAppsList(c *gin.Context) { s.mcpAppsCall(c, "list", "", "", nil) }
func (s *Server) handleMCPAppOpen(c *gin.Context)  { s.mcpAppsBody(c, "open") }
func (s *Server) handleMCPAppCall(c *gin.Context)  { s.mcpAppsBody(c, "call") }

func (s *Server) mcpAppsBody(c *gin.Context, op string) {
	bad := func() {
		msg := `body must be {"server": "<name>", "tool": "<name>", "args": {…}}`
		if op == "call" {
			msg = `body must be {"app": "<id from open>", "tool": "<name>", "args": {…}}`
		}
		artifactJSON(c, http.StatusBadRequest, gin.H{"error": "invalid_request", "message": msg})
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, mcpAppMaxBody))
	if err != nil {
		bad()
		return
	}
	var (
		openReq struct {
			Server string          `json:"server"`
			Tool   string          `json:"tool"`
			Args   json.RawMessage `json:"args"`
		}
		callReq struct {
			App  string          `json:"app"`
			Tool string          `json:"tool"`
			Args json.RawMessage `json:"args"`
		}
		into                any = &openReq
		target, tool, field     = &openReq.Server, &openReq.Tool, mcpServerPattern
		reqArgs                 = &openReq.Args
	)
	if op == "call" {
		into, target, tool, field, reqArgs = &callReq, &callReq.App, &callReq.Tool, mcpAppIDPattern, &callReq.Args
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil || dec.More() || !field.MatchString(*target) || !mcpToolPattern.MatchString(*tool) {
		bad()
		return
	}
	args := bytes.TrimSpace(*reqArgs)
	if len(args) == 0 || string(args) == "null" {
		args = []byte(`{}`)
	}
	if args[0] != '{' || len(args) > mcpAppMaxArgs {
		bad()
		return
	}
	s.mcpAppsCall(c, op, *target, *tool, json.RawMessage(args))
}

func (s *Server) mcpAppsCall(c *gin.Context, op, server, tool string, args json.RawMessage) {
	if s.mcpApps == nil {
		artifactJSON(c, http.StatusServiceUnavailable, gin.H{"error": "disabled", "message": "MCP is unavailable"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), mcpAppTimeout)
	defer cancel()
	v, code, m := s.mcpApps(ctx, op, server, tool, args)
	if code != "" {
		artifactJSON(c, mcpAppStatus(code), gin.H{"error": code, "message": m})
		return
	}
	artifactJSON(c, http.StatusOK, v)
}

func mcpAppStatus(code string) int {
	switch code {
	case "refused":
		return http.StatusConflict
	case "not_found":
		return http.StatusNotFound
	case "disabled":
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadGateway
	}
}
