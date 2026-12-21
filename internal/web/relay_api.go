// SPDX-License-Identifier: Apache-2.0

package web

// WEB-FULL a (sprint 0.2.30, on design 119 S3): the web app opened from
// the rysh website for a self-share sends its API calls as framed requests over the
// share's control channel, and the host answers them here. Only the share's
// registrant may call (R-6, SS-4), only the allow-list runs (reads, the
// approval response, a review comment), everything else answers "not over
// relay yet", and every call is one line in <ryshDir>/audit/remote.jsonl
// (never the payload). Design note: out/t3w-relay/design-webfull-a.md.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// RelayRequest is one web-app call framed over a session share.
type RelayRequest struct {
	ID     string          `json:"id"`
	Kind   string          `json:"kind"`             // "http" or "ws"
	Method string          `json:"method,omitempty"` // http
	Path   string          `json:"path,omitempty"`   // http, no query
	Action string          `json:"action,omitempty"` // ws
	Data   json.RawMessage `json:"data,omitempty"`
}

// RelayResponse answers a RelayRequest with its id.
type RelayResponse struct {
	ID     string          `json:"id"`
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// RelayCaller is who sent a relayed call, as the host knows it.
type RelayCaller struct {
	Sender     string // the server-stamped sender
	Registrant string // this daemon's own relay user id ("" = not known)
	ShareID    string
	RyshDir    string // where the audit line goes
}

// RelayMaxBody caps a relayed call's data; the server applies the same cap.
const RelayMaxBody = 1 << 20

// relayNotYet answers every call outside the allow-list.
const relayNotYet = "not over relay yet"

// relayHTTPReads are the HTTP reads a relayed call may make: GET, exact path.
var relayHTTPReads = map[string]func(*Server) gin.HandlerFunc{
	"/api/env":        func(s *Server) gin.HandlerFunc { return s.handleEnv },
	"/api/workspaces": func(s *Server) gin.HandlerFunc { return s.handleWorkspaces },
	"/api/layout":     func(s *Server) gin.HandlerFunc { return s.handleRelayLayout }, // WEB-FULL b2
}

// relayMirrorPrefix starts a mirror tab's and a mirror pane's id (actors
// mirrorTabIDPrefix): another share shown here, never this session's own.
const relayMirrorPrefix = "mirror:"

// relayInputMax caps one relayed line of input (WEB-FULL b2).
const relayInputMax = 16 << 10

// relayInputModes are the pane box's modes a relayed line may use; the
// pipeline mode stays off the relay.
var relayInputModes = map[string]bool{"shell": true, "ai": true, "chat": true, "rysh": true}

// relayReviewCalls are the review commands a relayed call may send: the diff
// reads and a comment. Sending a turn, approving, merging, deleting or
// resolving a comment stay off the relay (and merge_approve stays the owner
// door's alone, ledger 438).
var relayReviewCalls = map[string]bool{
	"diff_files": true, "diff_file": true, "comment_list": true, "comment_add": true,
}

// ServeRelay answers one relayed call.
func (s *Server) ServeRelay(ctx context.Context, who RelayCaller, req RelayRequest) RelayResponse {
	call := req.Action
	if req.Kind == "http" {
		call = req.Method + " " + req.Path
	}
	if len(call) > 96 {
		call = call[:96]
	}
	kind := req.Kind
	if len(kind) > 16 {
		kind = kind[:16]
	}
	audit := func(result, scope string) {
		AppendRemoteAudit(who.RyshDir, AuditEntry{Route: "relay", Source: who.Sender, Action: "api", Result: result,
			Detail: fmt.Sprintf("share=%s kind=%q call=%q scope=%s", who.ShareID, kind, call, scope)})
	}
	refuse := func(status int, scope, why string) RelayResponse {
		audit("refused", scope)
		return RelayResponse{ID: req.ID, Status: status, Error: why}
	}

	if who.Registrant == "" || who.Sender != who.Registrant {
		return refuse(http.StatusForbidden, "sender", "only the sharer can use a session share's web app")
	}
	if len(req.Data) > RelayMaxBody {
		return refuse(http.StatusRequestEntityTooLarge, "size", "the call is too large")
	}
	var res RelayResponse
	switch {
	case req.Kind == "http" && req.Method == http.MethodGet && relayHTTPReads[req.Path] != nil:
		res = s.relayHTTP(ctx, relayHTTPReads[req.Path](s), req.Path)
	case req.Kind == "ws" && relayReviewCalls[req.Action]:
		res = s.relayReview(ctx, req.Action, req.Data)
	case req.Kind == "ws" && req.Action == "approval_response":
		res = s.relayApproval(req.Data)
	case req.Kind == "ws" && req.Action == "submit_input":
		res = s.relayInput(req.Data)
	default:
		return refuse(http.StatusNotImplemented, "allow", relayNotYet)
	}
	res.ID = req.ID
	if res.Status == http.StatusOK {
		audit("ok", "allow")
	} else {
		audit("failed", "allow")
	}
	return res
}

// relayRecorder keeps a handler's status and body.
type relayRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *relayRecorder) Header() http.Header         { return r.header }
func (r *relayRecorder) Write(b []byte) (int, error) { return r.body.Write(b) }
func (r *relayRecorder) WriteHeader(status int)      { r.status = status }

// relayHTTP runs one allowed read handler in-process.
func (s *Server) relayHTTP(ctx context.Context, h gin.HandlerFunc, path string) RelayResponse {
	rec := &relayRecorder{header: http.Header{}, status: http.StatusOK}
	c, _ := gin.CreateTestContext(rec)
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return RelayResponse{Status: http.StatusBadRequest, Error: "bad path"}
	}
	c.Request = r
	h(c)
	status := c.Writer.Status()
	body := rec.body.Bytes()
	if !json.Valid(body) {
		return RelayResponse{Status: http.StatusBadGateway, Error: "the answer was not JSON"}
	}
	return RelayResponse{Status: status, Body: append(json.RawMessage(nil), body...)}
}

// relayReview runs one review command and waits for its one answer. The
// client is new for this call: it holds no door and no login, so every
// door-gated write is refused as from a shared door.
func (s *Server) relayReview(ctx context.Context, action string, data json.RawMessage) RelayResponse {
	var head struct {
		RequestID string `json:"request_id"`
	}
	if json.Unmarshal(data, &head) != nil || head.RequestID == "" {
		return RelayResponse{Status: http.StatusBadRequest, Error: "a review call needs a request_id"}
	}
	c := &wsClient{send: make(chan []byte, 1)}
	s.handleReview(c, action, data)
	select {
	case frame := <-c.send:
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(frame, &env) != nil {
			return RelayResponse{Status: http.StatusBadGateway, Error: "the answer was not understood"}
		}
		return RelayResponse{Status: http.StatusOK, Body: env.Data}
	case <-ctx.Done():
		return RelayResponse{Status: http.StatusGatewayTimeout, Error: "the review did not answer in time"}
	}
}

// relayApproval answers a pending approval as the socket's approval_response
// does, with its checks answered to this call instead of the hub. A relayed
// answer must name a request this host forwarded for that pane, still open
// (CHROME b A2-cli); anything else is 409 and publishes nothing.
func (s *Server) relayApproval(data json.RawMessage) RelayResponse {
	var cmd struct {
		PaneID    string `json:"pane_id"`
		RequestID string `json:"request_id"`
		Decision  string `json:"decision"`
	}
	switch {
	case json.Unmarshal(data, &cmd) != nil:
		return RelayResponse{Status: http.StatusBadRequest, Error: "malformed approval_response"}
	case cmd.PaneID == "":
		return RelayResponse{Status: http.StatusBadRequest, Error: "approval_response needs a pane_id"}
	case !validApprovalDecision(cmd.Decision):
		return RelayResponse{Status: http.StatusBadRequest, Error: fmt.Sprintf("unknown approval decision %q", cmd.Decision)}
	case !s.claimOpenApproval(cmd.PaneID, cmd.RequestID):
		return RelayResponse{Status: http.StatusConflict, Error: "this request is not open on that pane (never asked here, withdrawn or already answered)"}
	}
	s.handleCommand("approval_response", data)
	return RelayResponse{Status: http.StatusOK, Body: json.RawMessage(`{"sent":true}`)}
}

// handleRelayLayout answers the relay page's GET /api/layout (WEB-FULL b2): the
// session's layout as the daemon socket's structural snapshot has it (ids, titles,
// lanes, per-pane flags; no output, no histories), without mirror tabs.
func (s *Server) handleRelayLayout(c *gin.Context) {
	snap := s.snapshotMessageStructural()
	if snap == nil {
		c.JSON(http.StatusGatewayTimeout, gin.H{"error": "the session did not answer"})
		return
	}
	out := *snap
	out.Tabs = []domain.TabSnapshot{}
	for _, t := range snap.Tabs {
		if !strings.HasPrefix(t.ID, relayMirrorPrefix) {
			out.Tabs = append(out.Tabs, t)
		}
	}
	if strings.HasPrefix(out.ActiveTabID, relayMirrorPrefix) || strings.HasPrefix(out.ActivePaneID, relayMirrorPrefix) {
		out.ActiveTabID, out.ActivePaneID = "", ""
		if len(out.Tabs) > 0 {
			out.ActiveTabID, out.ActivePaneID = out.Tabs[0].ID, out.Tabs[0].ActivePaneID
		}
	}
	c.JSON(http.StatusOK, out)
}

// relayInput types one line into one of this session's own panes, as the
// socket's submit_input does (WEB-FULL b2). The server lets it through only
// with the take held by the caller's own fresh sign-in.
func (s *Server) relayInput(data json.RawMessage) RelayResponse {
	var cmd struct {
		PaneID string `json:"pane_id"`
		Mode   string `json:"mode"`
		Text   string `json:"text"`
	}
	switch {
	case json.Unmarshal(data, &cmd) != nil:
		return RelayResponse{Status: http.StatusBadRequest, Error: "malformed submit_input"}
	case cmd.PaneID == "":
		return RelayResponse{Status: http.StatusBadRequest, Error: "submit_input needs a pane_id"}
	case !relayInputModes[cmd.Mode]:
		return RelayResponse{Status: http.StatusBadRequest, Error: "submit_input over relay takes the shell, ai, chat or rysh mode"}
	case cmd.Text == "":
		return RelayResponse{Status: http.StatusBadRequest, Error: "submit_input needs text"}
	case len(cmd.Text) > relayInputMax:
		return RelayResponse{Status: http.StatusRequestEntityTooLarge, Error: "the input is too large"}
	case strings.ContainsRune(cmd.Text, 0):
		return RelayResponse{Status: http.StatusBadRequest, Error: "the input has a NUL"}
	}
	snap := s.snapshotMessageStructural()
	if snap == nil {
		return RelayResponse{Status: http.StatusGatewayTimeout, Error: "the session did not answer"}
	}
	if !relayOwnPane(snap, cmd.PaneID) {
		return RelayResponse{Status: http.StatusNotFound, Error: "no such pane in this session"}
	}
	if err := s.pub.Send(msg.T("ws", "inbox"), &msg.MsgSubmitInput{Text: cmd.Text, Mode: cmd.Mode, PaneID: cmd.PaneID}); err != nil {
		return RelayResponse{Status: http.StatusBadGateway, Error: "the input was not delivered"}
	}
	return RelayResponse{Status: http.StatusOK, Body: json.RawMessage(`{"sent":true}`)}
}

// relayOwnPane reports whether paneID is a pane of this session's own tabs
// (never a mirror of another share's).
func relayOwnPane(snap *domain.WorkspaceSnapshot, paneID string) bool {
	if strings.HasPrefix(paneID, relayMirrorPrefix) {
		return false
	}
	for _, t := range snap.Tabs {
		if strings.HasPrefix(t.ID, relayMirrorPrefix) {
			continue
		}
		for _, l := range t.Lanes {
			for _, g := range l.PaneGroups {
				for _, p := range g.Panes {
					if p.ID == paneID {
						return true
					}
				}
			}
		}
	}
	return false
}
