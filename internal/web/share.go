// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SC-C4 part C (C4; rysh-cli out/sc-c4-part-c.md, contract agreed with desktop
// 2026-11-20): the desktop header's share controls. share_control hands
// control of the share that holds pane_id to to_user_id (control mode only:
// read_only otherwise); share_follow moves the viewer's own view with the
// sharer (any socket); share_presence is broadcast whenever a share's
// presence changes. The workspace does the work; this layer validates,
// forwards and answers the asking client with its request_id.

const shareCommandTimeout = 15 * time.Second

func (s *Server) handleShareControl(c *wsClient, data json.RawMessage) {
	const action = "share_control"
	var req struct {
		RequestID string `json:"request_id"`
		PaneID    string `json:"pane_id"`
		ToUserID  string `json:"to_user_id"`
	}
	if json.Unmarshal(data, &req) != nil || req.RequestID == "" {
		return // unanswerable, as with company_write
	}
	send := shareSender(c, action, req.RequestID)
	switch {
	case !s.ControlEnabled():
		send(map[string]any{"error": "read_only", "message": "handing control needs control mode; this view is read-only"})
		return
	case req.PaneID == "" || req.ToUserID == "":
		send(map[string]any{"error": "bad_request", "message": "share_control needs pane_id and to_user_id"})
		return
	}
	pub := s.pub
	go func() {
		res, err := pub.Request(msg.T("ws", "inbox"), &msg.MsgShareControlRequest{PaneID: req.PaneID, ToUserID: req.ToUserID}, shareCommandTimeout)
		r, ok := res.(*msg.MsgShareControlReply)
		switch {
		case err != nil || !ok:
			send(map[string]any{"error": "error", "message": "the daemon did not answer"})
		case r.Code != "":
			send(map[string]any{"error": r.Code, "message": r.Error})
		default:
			send(map[string]any{"controller_user_id": r.ControllerUserID})
		}
	}()
}

func (s *Server) handleShareFollow(c *wsClient, data json.RawMessage) {
	const action = "share_follow"
	var req struct {
		RequestID string `json:"request_id"`
		PaneID    string `json:"pane_id"`
		On        bool   `json:"on"`
	}
	if json.Unmarshal(data, &req) != nil || req.RequestID == "" {
		return
	}
	send := shareSender(c, action, req.RequestID)
	if req.PaneID == "" {
		send(map[string]any{"error": "bad_request", "message": "share_follow needs pane_id"})
		return
	}
	pub := s.pub
	go func() {
		res, err := pub.Request(msg.T("ws", "inbox"), &msg.MsgShareFollowRequest{PaneID: req.PaneID, On: req.On}, shareCommandTimeout)
		r, ok := res.(*msg.MsgShareFollowReply)
		switch {
		case err != nil || !ok:
			send(map[string]any{"error": "error", "message": "the daemon did not answer"})
		case r.Code != "":
			send(map[string]any{"error": r.Code, "message": r.Error})
		default:
			send(map[string]any{"following": r.Following})
		}
	}()
}

// shareSender answers the asking client only, with request_id echoed.
func shareSender(c *wsClient, action, requestID string) func(map[string]any) {
	return func(reply map[string]any) {
		reply["request_id"] = requestID
		if out, err := json.Marshal(map[string]any{"type": action, "data": reply}); err == nil {
			c.trySend(out)
		}
	}
}

// subscribeSharePresence broadcasts each share presence event to every client
// as share_presence; me_user_id is the daemon's own user id on the server
// ("" until it is known).
func (s *Server) subscribeSharePresence() error {
	if s.nc == nil {
		return nil
	}
	_, err := s.nc.Subscribe(msg.T("share", "presence"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil {
			return
		}
		d, err := s.codecs.Decode(env.TypeTag, env.Payload)
		if err != nil {
			return
		}
		ev, ok := d.(*msg.MsgSharePresenceEvent)
		if !ok {
			return
		}
		var p struct {
			Viewers          []json.RawMessage `json:"viewers"`
			Guests           int               `json:"guests"`
			ControllerUserID string            `json:"controller_user_id"`
			SharerUserID     string            `json:"sharer_user_id"`
		}
		if json.Unmarshal(ev.Presence, &p) != nil {
			return
		}
		if p.Viewers == nil {
			p.Viewers = []json.RawMessage{}
		}
		paneID := ""
		if len(ev.PaneIDs) > 0 {
			paneID = ev.PaneIDs[0]
		}
		out, err := json.Marshal(map[string]any{"type": "share_presence", "data": map[string]any{
			"pane_id": paneID, "pane_ids": ev.PaneIDs, "share_id": ev.ShareID, "viewers": p.Viewers, "guests": p.Guests,
			"controller_user_id": p.ControllerUserID, "sharer_user_id": p.SharerUserID, "me_user_id": ev.MeUserID,
		}})
		if err == nil {
			s.hub.sendAll(out)
		}
	})
	return err
}
