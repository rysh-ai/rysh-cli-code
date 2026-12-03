// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// P3c-2 (design 101 PM-3c, security-lead ledger 358): a controlling share
// subscriber asks the source PTY for its own size. The size was bounded only
// below; an absurd one (the PTY ioctl takes 16-bit values) is now refused, and
// a sane one still reaches the pane.
func TestP3c2RemoteResizeIsBoundedAbove(t *testing.T) {
	nc, _ := startJetStreamNATS(t, t.TempDir())
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	rec := recordSubject(t, nc, msg.T("pane", "*", "inbox"))
	u := &UpstreamShareActor{pub: pub, entityID: "src-pane", mode: "control"}

	for _, dims := range []string{`{"rows":100000,"cols":80}`, `{"rows":40,"cols":70000}`, `{"rows":1001,"cols":80}`} {
		u.handleRemoteResize(&msg.MsgUpstreamCommand{CommandType: "resize", Payload: dims})
	}
	u.handleRemoteResize(&msg.MsgUpstreamCommand{CommandType: "resize", Payload: `{"rows":60,"cols":220}`})
	rec.waitFor(t, 1)
	settle(t, nc)

	_, payloads := rec.seen()
	if len(payloads) != 1 {
		t.Fatalf("got %d resize messages, want only the sane one", len(payloads))
	}
	var m msg.MsgPaneResize
	if err := json.Unmarshal(payloads[0], &m); err != nil || m.Rows != 60 || m.Cols != 220 {
		t.Fatalf("resize reaching the pane = %+v (%v), want 60x220", m, err)
	}
}
