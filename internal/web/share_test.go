// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SC-C4 part C (C4): the desktop header's contract. share_control and
// share_follow go to the workspace as typed requests and come back as frames
// that echo request_id; share_control needs a control-mode socket
// (read_only otherwise); a presence event is broadcast as share_presence.

type shareFrame struct {
	Type string                 `json:"type"`
	Data map[string]interface{} `json:"data"`
}

func shareServer(t *testing.T, control bool) (*Server, *wsClient, <-chan interface{}) {
	t.Helper()
	nc := startInProcessNATS(t)
	codecs := msg.DefaultCodecRegistry()
	pub := msg.NewNATSPublisher(nc, codecs)
	s := NewServer(23238, "share-test", pub, nc, pub.Codecs())
	s.SetControl(control)
	s.hub = newHub()
	got := make(chan interface{}, 8)
	sub, err := nc.Subscribe(msg.T("ws", "inbox"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil {
			return
		}
		d, err := codecs.Decode(env.TypeTag, env.Payload)
		if err != nil {
			return
		}
		got <- d
		re := msg.RequestEnvelope{ReplyTo: env.ReplyTo, NC: nc, Codecs: codecs}
		switch r := d.(type) {
		case *msg.MsgShareControlRequest:
			if r.ToUserID == "u-refused" {
				_ = re.Reply(&msg.MsgShareControlReply{Code: "forbidden", Error: "only the sharer gives control"})
				return
			}
			_ = re.Reply(&msg.MsgShareControlReply{ControllerUserID: r.ToUserID})
		case *msg.MsgShareFollowRequest:
			_ = re.Reply(&msg.MsgShareFollowReply{Following: r.On})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	_ = nc.Flush()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.hub.run(ctx)
	c := &wsClient{hub: s.hub, send: make(chan []byte, 8)}
	s.hub.register <- c
	return s, c, got
}

func nextShareFrame(t *testing.T, c *wsClient, typ string) shareFrame {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case raw := <-c.send:
			var f shareFrame
			if json.Unmarshal(raw, &f) == nil && f.Type == typ {
				return f
			}
		case <-deadline:
			t.Fatalf("no %s frame", typ)
		}
	}
}

func TestShareControlCommand(t *testing.T) {
	s, c, got := shareServer(t, true)
	s.handleClientCommand(c, "share_control", json.RawMessage(`{"request_id":"r1","pane_id":"mirror:s1:p1","to_user_id":"u-ada"}`))
	f := nextShareFrame(t, c, "share_control")
	if f.Data["request_id"] != "r1" || f.Data["controller_user_id"] != "u-ada" {
		t.Fatalf("frame = %+v", f)
	}
	if req, ok := (<-got).(*msg.MsgShareControlRequest); !ok || req.PaneID != "mirror:s1:p1" || req.ToUserID != "u-ada" {
		t.Fatalf("daemon saw %+v", req)
	}
	s.handleClientCommand(c, "share_control", json.RawMessage(`{"request_id":"r2","pane_id":"p1","to_user_id":"u-refused"}`))
	f = nextShareFrame(t, c, "share_control")
	if f.Data["request_id"] != "r2" || f.Data["error"] != "forbidden" {
		t.Fatalf("refusal frame = %+v", f)
	}
}

func TestShareControlNeedsAControlSocketAndAPane(t *testing.T) {
	s, c, got := shareServer(t, false)
	s.handleClientCommand(c, "share_control", json.RawMessage(`{"request_id":"r1","pane_id":"p1","to_user_id":"u-ada"}`))
	if f := nextShareFrame(t, c, "share_control"); f.Data["error"] != "read_only" || f.Data["request_id"] != "r1" {
		t.Fatalf("view-mode socket: %+v", f)
	}
	s2, c2, _ := shareServer(t, true)
	for _, body := range []string{`{"request_id":"r3","to_user_id":"u-ada"}`, `{"request_id":"r4","pane_id":"p1"}`} {
		s2.handleClientCommand(c2, "share_control", json.RawMessage(body))
		if f := nextShareFrame(t, c2, "share_control"); f.Data["error"] != "bad_request" {
			t.Errorf("%s: %+v", body, f)
		}
	}
	// No request_id (or not JSON) is unanswerable, as with company_write: no frame.
	s2.handleClientCommand(c2, "share_control", json.RawMessage(`not json`))
	select {
	case raw := <-c2.send:
		t.Fatalf("an unanswerable request got a frame: %s", raw)
	case <-time.After(300 * time.Millisecond):
	}
	select {
	case d := <-got:
		t.Fatalf("a refused command reached the daemon: %+v", d)
	default:
	}
}

func TestShareFollowCommand(t *testing.T) {
	s, c, got := shareServer(t, false) // follow moves only the viewer's own view: any socket
	s.handleClientCommand(c, "share_follow", json.RawMessage(`{"request_id":"f1","pane_id":"mirror:s1:p1","on":true}`))
	f := nextShareFrame(t, c, "share_follow")
	if f.Data["request_id"] != "f1" || f.Data["following"] != true {
		t.Fatalf("frame = %+v", f)
	}
	if req, ok := (<-got).(*msg.MsgShareFollowRequest); !ok || !req.On || req.PaneID != "mirror:s1:p1" {
		t.Fatalf("daemon saw %+v", req)
	}
}

func TestSharePresenceIsBroadcast(t *testing.T) {
	s, c, _ := shareServer(t, false)
	if err := s.subscribeSharePresence(); err != nil {
		t.Fatal(err)
	}
	_ = s.nc.Flush()
	ev := &msg.MsgSharePresenceEvent{ShareID: "s1", MeUserID: "u-me", PaneIDs: []string{"mirror:s1:p1", "mirror:s1:p2"},
		Presence: json.RawMessage(`{"viewers":[{"user_id":"u-ada","name":"Ada","surface":"web","following":true,"controlling":false,"typing":false}],"guests":1,"controller_user_id":"u-sharer","sharer_user_id":"u-sharer"}`)}
	if err := s.pub.Send(msg.T("share", "presence"), ev); err != nil {
		t.Fatal(err)
	}
	f := nextShareFrame(t, c, "share_presence")
	if f.Data["share_id"] != "s1" || f.Data["pane_id"] != "mirror:s1:p1" || f.Data["sharer_user_id"] != "u-sharer" ||
		f.Data["controller_user_id"] != "u-sharer" || f.Data["guests"] != float64(1) {
		t.Fatalf("frame = %+v", f)
	}
	viewers, _ := f.Data["viewers"].([]interface{})
	if len(viewers) != 1 {
		t.Fatalf("viewers = %v", f.Data["viewers"])
	}
	if f.Data["me_user_id"] != "u-me" {
		t.Errorf("me_user_id = %v, want u-me", f.Data["me_user_id"])
	}
}
