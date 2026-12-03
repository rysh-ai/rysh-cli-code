// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CW-N1 (out/cw-n1-design.md A.3/A.4, security-lead 1174 CW-2): the desktop's
// Publish link. artifact_publish answers the asking client only, with its
// request_id: the page link is in that one reply and in no broadcast, pane
// output or share frame. artifact_comments tells every local client that a
// comment is queued; it carries no comment text.

const artifactPublishTimeout = 20 * time.Second

func (s *Server) handleArtifactPublish(c *wsClient, data json.RawMessage) {
	const action = "artifact_publish"
	var req struct {
		RequestID  string `json:"request_id"`
		PaneID     string `json:"pane_id"`
		Name       string `json:"name"`
		TTLSeconds int64  `json:"ttl_seconds"`
		Label      string `json:"label"`
		Comments   bool   `json:"comments"`
	}
	if json.Unmarshal(data, &req) != nil || req.RequestID == "" {
		return
	}
	send := shareSender(c, action, req.RequestID)
	switch {
	case !s.ControlEnabled():
		send(map[string]any{"error": "read_only", "message": "publishing needs control mode; this view is read-only"})
		return
	case req.PaneID == "" || req.Name == "":
		send(map[string]any{"error": "bad_request", "message": "artifact_publish needs pane_id and name"})
		return
	}
	pub := s.pub
	go func() {
		res, err := pub.Request(msg.T("ws", "inbox"), &msg.MsgArtifactPublishRequest{PaneID: req.PaneID, Name: req.Name,
			TTLSeconds: req.TTLSeconds, Label: req.Label, Comments: req.Comments}, artifactPublishTimeout)
		r, ok := res.(*msg.MsgArtifactPublishReply)
		switch {
		case err != nil || !ok:
			send(map[string]any{"error": "error", "message": "the daemon did not answer"})
		case r.Code != "":
			send(map[string]any{"error": r.Code, "message": r.Error})
		default:
			send(map[string]any{"url": r.URL, "link_id": r.LinkID, "expires_at": r.ExpiresAt})
		}
	}()
}

// subscribeArtifactComments broadcasts each queued-comment notice as
// artifact_comments {pane_id, share_id, name, queued}.
func (s *Server) subscribeArtifactComments() error {
	if s.nc == nil {
		return nil
	}
	_, err := s.nc.Subscribe(msg.T("artifact", "comments"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil {
			return
		}
		d, err := s.codecs.Decode(env.TypeTag, env.Payload)
		if err != nil {
			return
		}
		ev, ok := d.(*msg.MsgArtifactCommentsEvent)
		if !ok {
			return
		}
		out, err := json.Marshal(map[string]any{"type": "artifact_comments", "data": map[string]any{
			"pane_id": ev.PaneID, "share_id": ev.ShareID, "name": ev.Name, "queued": ev.Queued,
		}})
		if err == nil {
			s.hub.sendAll(out)
		}
	})
	return err
}
