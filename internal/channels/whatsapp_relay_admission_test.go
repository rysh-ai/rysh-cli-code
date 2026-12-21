// SPDX-License-Identifier: Apache-2.0

package channels

// ASSIST-WA F0 checks (security-lead-rysh-code row 16123):
//   A1 the sender of a relayed message is the payload's sender_id, the id the
//      server took from Meta's signed webhook; nothing else in the payload
//      (metadata keys) can stand in for it or for the thread;
//   A2 a relay whose upstream is broken (no connection id because the
//      credentials fetch failed, or an upstream that does not answer) does
//      not start, binds no local webhook in its place, and admits nothing.

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func TestRelayInboundSenderIsThePayloadSender(t *testing.T) {
	t.Chdir(t.TempDir())
	w := NewWhatsAppAdapter(relayCfg())
	data, err := json.Marshal(relayInbound{
		ChannelType: "whatsapp", ConnectionID: "conn-1", WorkspaceID: "ws-1",
		SenderID: "447700900999", MessageID: "wamid.A1", Content: "hi", Timestamp: time.Now().Unix(),
		Metadata: map[string]string{"sender_id": "447700900123", "SenderID": "447700900123",
			"from": "447700900123", "thread_id": "447700900123"},
	})
	if err != nil {
		t.Fatal(err)
	}
	w.handleRelayInbound(data, false)
	select {
	case im := <-w.inbound:
		if im.SenderID != "447700900999" || im.ThreadID != "447700900999" {
			t.Fatalf("sender %q thread %q, want the payload sender 447700900999 for both (metadata must not stand in)", im.SenderID, im.ThreadID)
		}
	default:
		t.Fatal("the relayed message was not delivered")
	}
}

func TestRelayWithBrokenUpstreamAdmitsNothing(t *testing.T) {
	t.Chdir(t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + ln.Addr().String()
	_ = ln.Close()

	noConn := relayCfg()
	noConn.RelayConnectionID = "" // the credentials fetch failed: no connection id
	unreachable := relayCfg()
	unreachable.RelayURL = dead
	for name, c := range map[string]msg.ChannelConfig{"no connection id": noConn, "upstream not answering": unreachable} {
		w := NewWhatsAppAdapter(c)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := w.Start(ctx)
		cancel()
		if err == nil {
			_ = w.Stop()
			t.Errorf("%s: Start succeeded, want an error", name)
			continue
		}
		w.mu.Lock()
		srv, addr, conn := w.server, w.addr, w.relayConn
		w.mu.Unlock()
		if srv != nil || addr != "" {
			t.Errorf("%s: a local webhook was bound (%q) after a failed relay start", name, addr)
		}
		if conn != nil {
			t.Errorf("%s: a relay connection is held after a failed start", name)
		}
		if n := drain(w); n != 0 {
			t.Errorf("%s: %d message(s) admitted by a relay that never started", name, n)
		}
	}
}
