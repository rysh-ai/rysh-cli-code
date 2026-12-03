// SPDX-License-Identifier: Apache-2.0

package web

// E7-ART: the artifact API of the embedded web UI and the desktop app
// (design out/e7-art-design.md; security-lead ledger 488, I-4/I-5).
//
//	GET /api/panes/:id/artifacts        -> {artifacts:[{name,size,mtime}]}
//	GET /api/panes/:id/artifacts/:name  -> {name,size,html}
//
// Both sit behind the login gate (authMiddleware, applied to every route in
// Start). The answer is JSON only, with nosniff and a default-src 'none' CSP:
// the daemon never serves an artifact as text/html from its own origin, so a
// direct navigation shows inert JSON. The reader itself (sandbox, policy,
// no-follow, 5 MiB cap) lives in actors next to the share relay and is
// injected via SetArtifactReader, because web cannot import actors. The name
// is re-validated here before the reader is called.
//
// ##artifact open is relayed to clients as {"type":"artifact_open",
// "data":{"pane_id","name"}} (subscribeArtifactOpen), mirroring web_activate.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// artifactNamePattern must match actors.artifactNamePattern.
var artifactNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}\.html$`)

const artifactCSP = "default-src 'none'; frame-ancestors 'none'"

// SetArtifactReader injects the artifact reader. op is "list" or "read";
// it returns the reply value, or an error code + message ("" code = ok).
// Call before Start.
func (s *Server) SetArtifactReader(fn func(op, paneID, name string) (any, string, string)) {
	s.artifactRead = fn
}

func (s *Server) registerArtifactAPI(r gin.IRouter) {
	r.GET("/api/panes/:id/artifacts", s.handleArtifactList)
	r.GET("/api/panes/:id/artifacts/:name", s.handleArtifactRead)
}

// artifactJSON writes v as JSON with the artifact headers, whatever the status.
func artifactJSON(c *gin.Context, status int, v any) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		status = http.StatusInternalServerError
		b.Reset()
		b.WriteString(`{"error":"io_error"}`)
	}
	h := c.Writer.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", artifactCSP)
	h.Set("Cache-Control", "no-store")
	c.Data(status, "application/json", bytes.TrimRight(b.Bytes(), "\n"))
}

func artifactStatus(code string) int {
	switch code {
	case "invalid_name":
		return http.StatusBadRequest
	case "not_found", "pane_not_found":
		return http.StatusNotFound
	case "denied":
		return http.StatusForbidden
	case "too_large":
		return http.StatusRequestEntityTooLarge
	case "disabled":
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func (s *Server) artifactCall(c *gin.Context, op, name string) {
	pane := c.Param("id")
	if !paneIDPattern.MatchString(pane) {
		artifactJSON(c, http.StatusBadRequest, gin.H{"error": "invalid_pane", "message": "invalid pane id"})
		return
	}
	if op == "read" && !artifactNamePattern.MatchString(name) {
		artifactJSON(c, http.StatusBadRequest, gin.H{"error": "invalid_name", "message": "invalid artifact name"})
		return
	}
	if s.artifactRead == nil {
		artifactJSON(c, http.StatusServiceUnavailable, gin.H{"error": "disabled", "message": "artifacts are not available"})
		return
	}
	reply, code, message := s.artifactRead(op, pane, name)
	if code != "" {
		artifactJSON(c, artifactStatus(code), gin.H{"error": code, "message": message})
		return
	}
	artifactJSON(c, http.StatusOK, reply)
}

func (s *Server) handleArtifactList(c *gin.Context) { s.artifactCall(c, "list", "") }

func (s *Server) handleArtifactRead(c *gin.Context) { s.artifactCall(c, "read", c.Param("name")) }

// subscribeArtifactOpen forwards ##artifact open notices to WebSocket clients
// as an "artifact_open" message (the web_activate path). A notice with an
// invalid name is dropped.
func (s *Server) subscribeArtifactOpen() {
	sub, err := s.nc.Subscribe(msg.T("pane", "*", "artifact", "open"), func(natMsg *nats.Msg) {
		var env msg.NATSEnvelope
		if err := json.Unmarshal(natMsg.Data, &env); err != nil {
			return
		}
		decoded, err := s.codecs.Decode(env.TypeTag, env.Payload)
		if err != nil {
			return
		}
		note, ok := decoded.(*msg.MsgArtifactOpen)
		if !ok || !artifactNamePattern.MatchString(note.Name) {
			return
		}

		// Subject: {session}.pane.<paneID>.artifact.open
		paneID := note.PaneID
		if paneID == "" {
			parts := strings.Split(natMsg.Subject, ".")
			if len(parts) >= 3 {
				paneID = parts[2]
			}
		}

		data, err := json.Marshal(map[string]interface{}{
			"type": "artifact_open",
			"data": map[string]interface{}{
				"pane_id": paneID,
				"name":    note.Name,
			},
		})
		if err != nil {
			return
		}
		s.hub.sendAll(data)
	})
	if err != nil {
		s.logger.Error("failed to subscribe to artifact open", "err", err)
		return
	}
	s.artifactOpenSub = sub
}
