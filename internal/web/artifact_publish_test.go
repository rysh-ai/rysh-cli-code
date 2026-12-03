// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CW-N1 (security-lead 1174 CW-2): the page link from artifact_publish reaches
// only the client that asked. A second local client and the share relay get
// no frame with the token. Synthetic token only.

const fakeArtifactToken = "fake-artifact-token-for-tests-only"

func TestArtifactPublishReachesOnlyTheAskingClient(t *testing.T) {
	nc := startInProcessNATS(t)
	codecs := msg.DefaultCodecRegistry()
	pub := msg.NewNATSPublisher(nc, codecs)
	s := NewServer(23239, "artifact-test", pub, nc, pub.Codecs())
	s.SetControl(true)
	s.hub = newHub()
	var asked *msg.MsgArtifactPublishRequest
	sub, err := nc.Subscribe(msg.T("ws", "inbox"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil {
			return
		}
		d, err := codecs.Decode(env.TypeTag, env.Payload)
		if err != nil {
			return
		}
		if r, ok := d.(*msg.MsgArtifactPublishRequest); ok {
			asked = r
			re := msg.RequestEnvelope{ReplyTo: env.ReplyTo, NC: nc, Codecs: codecs}
			_ = re.Reply(&msg.MsgArtifactPublishReply{URL: "https://rysh.example/ga#" + fakeArtifactToken, LinkID: "l-1", ExpiresAt: "2026-11-27T15:00:00Z"})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	// Everything else on the bus: a share relay or any listener would see it here.
	var leaked []string
	all, err := nc.Subscribe(">", func(m *nats.Msg) {
		if strings.Contains(string(m.Data), fakeArtifactToken) && !strings.HasPrefix(m.Subject, "_INBOX.") {
			leaked = append(leaked, m.Subject)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = all.Unsubscribe() })
	_ = nc.Flush()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.hub.run(ctx)
	asker := &wsClient{hub: s.hub, send: make(chan []byte, 8)}
	other := &wsClient{hub: s.hub, send: make(chan []byte, 8)}
	s.hub.register <- asker
	s.hub.register <- other

	s.handleClientCommand(asker, "artifact_publish", json.RawMessage(`{"request_id":"r1","pane_id":"p1","name":"a.html","ttl_seconds":3600,"comments":true,"label":"Q4"}`))
	f := nextShareFrame(t, asker, "artifact_publish")
	if f.Data["request_id"] != "r1" || f.Data["url"] != "https://rysh.example/ga#"+fakeArtifactToken || f.Data["link_id"] != "l-1" {
		t.Fatalf("frame = %+v", f)
	}
	if asked == nil || asked.PaneID != "p1" || asked.Name != "a.html" || asked.TTLSeconds != 3600 || !asked.Comments || asked.Label != "Q4" {
		t.Fatalf("request = %+v", asked)
	}
	time.Sleep(200 * time.Millisecond)
	for len(other.send) > 0 {
		if raw := <-other.send; strings.Contains(string(raw), fakeArtifactToken) {
			t.Fatal("a second local client got the link")
		}
	}
	if len(leaked) > 0 {
		t.Fatalf("the link went out on %v", leaked)
	}
}

func TestArtifactPublishNeedsControlModeAndFields(t *testing.T) {
	s, c, got := shareServer(t, false)
	s.handleClientCommand(c, "artifact_publish", json.RawMessage(`{"request_id":"r1","pane_id":"p1","name":"a.html"}`))
	if f := nextShareFrame(t, c, "artifact_publish"); f.Data["error"] != "read_only" {
		t.Fatalf("read-only frame = %+v", f)
	}
	s2, c2, _ := shareServer(t, true)
	s2.handleClientCommand(c2, "artifact_publish", json.RawMessage(`{"request_id":"r2","pane_id":"p1"}`))
	if f := nextShareFrame(t, c2, "artifact_publish"); f.Data["error"] != "bad_request" {
		t.Fatalf("no-name frame = %+v", f)
	}
	select {
	case d := <-got:
		t.Fatalf("a refused publish reached the workspace: %T", d)
	default:
	}
}

func TestArtifactCommentsNoticeCarriesNoText(t *testing.T) {
	s, c, _ := shareServer(t, true)
	if err := s.subscribeArtifactComments(); err != nil {
		t.Fatal(err)
	}
	_ = s.nc.Flush()
	_ = s.pub.Send(msg.T("artifact", "comments"), &msg.MsgArtifactCommentsEvent{ShareID: "s1", PaneID: "p1", Name: "a.html", Queued: 2})
	f := nextShareFrame(t, c, "artifact_comments")
	if f.Data["pane_id"] != "p1" || f.Data["name"] != "a.html" || f.Data["queued"] != float64(2) || len(f.Data) != 4 {
		t.Fatalf("frame = %+v", f)
	}
}
