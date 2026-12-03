// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/needsyou"
)

// PWA row (0.2.21; rysh-server docs/pwa-push-api.md) C2: a reply from the
// user's phone arrives on this daemon's own literal subject
// ws.<ws>.pane.reply.<daemon_id> (server-written). It is typed into the pane
// as literal input plus Enter only while that pane needs you now AND the
// notify_id is the pane's current wait; control characters are refused again;
// one request_id is applied once. Two in-process NATS servers stand in for the
// session bus and the server.

const pwaDaemon = "0123456789abcdef0123456789abcdef"

type pwaRig struct {
	t       *testing.T
	local   *nats.Conn
	up      *nats.Conn
	waits   *needsyou.Waits
	needs   map[string]bool
	mu      sync.Mutex
	typed   []string
	runner  *paneReplyRunner
	subject string
}

func newPWARig(t *testing.T) *pwaRig {
	r := &pwaRig{t: t, local: newABLATestNATS(t), up: newABLATestNATS(t), waits: needsyou.NewWaits(), needs: map[string]bool{"pane-a": true}}
	sub, err := r.local.Subscribe(msg.T("pane", "pane-a", "rawinput"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		var in msg.MsgRawKeyInput
		if json.Unmarshal(m.Data, &env) == nil && json.Unmarshal(env.Payload, &in) == nil {
			r.mu.Lock()
			r.typed = append(r.typed, string(in.Data))
			r.mu.Unlock()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	_ = r.local.Flush()
	pub := msg.NewNATSPublisher(r.local, msg.DefaultCodecRegistry())
	run, err := startPaneReplyRunner(pub, r.up, "ws1", pwaDaemon, r.waits, func(pane string) bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.needs[pane]
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(run.Stop)
	r.runner = run
	r.subject = "ws.ws1.pane_reply." + pwaDaemon
	return r
}

func (r *pwaRig) reply(subject, pane, text, requestID, notifyID string) {
	r.t.Helper()
	b, _ := json.Marshal(map[string]string{"pane_id": pane, "text": text, "request_id": requestID, "notify_id": notifyID, "user_id": "u1"})
	if err := r.up.Publish(subject, b); err != nil {
		r.t.Fatal(err)
	}
	_ = r.up.Flush()
}

func (r *pwaRig) typedNow(wait time.Duration) []string {
	time.Sleep(wait)
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.typed...)
}

func TestPaneReplyIsTypedOnceIntoAWaitingPane(t *testing.T) {
	r := newPWARig(t)
	r.waits.Open("pane-a", "n-1")
	r.reply(r.subject, "pane-a", "yes, go on", "req-1", "n-1")
	r.reply(r.subject, "pane-a", "yes, go on", "req-1", "n-1") // the same request again
	got := r.typedNow(300 * time.Millisecond)
	if len(got) != 1 || got[0] != "yes, go on\r" {
		t.Fatalf("typed %q", got)
	}
	if r.waits.Current("pane-a") != "" {
		t.Fatal("the wait stays open after its reply (one reply per wait)")
	}
}

func TestPaneReplyIsDroppedWhenItCannotApply(t *testing.T) {
	r := newPWARig(t)
	r.waits.Open("pane-a", "n-2")
	r.reply(r.subject, "pane-a", "late answer", "req-a", "n-1")                                  // an older wait
	r.reply(r.subject, "pane-a", "\x1b[2J rm -rf", "req-b", "n-2")                               // control characters
	r.reply(r.subject, "pane-b", "other pane", "req-c", "n-2")                                   // not this wait's pane
	r.reply("ws.ws1.pane.reply.ffffffffffffffffffffffffffffffff", "pane-a", "x", "req-d", "n-2") // another daemon's subject
	r.mu.Lock()
	r.needs["pane-a"] = false
	r.mu.Unlock()
	r.reply(r.subject, "pane-a", "no longer waiting", "req-e", "n-2") // the pane moved on
	if got := r.typedNow(300 * time.Millisecond); len(got) != 0 {
		t.Fatalf("typed %q", got)
	}
}

// Only a literal subject with a minted id starts (no wildcard, no fallback).
func TestPaneReplyRunnerRefusesANonLiteralSubject(t *testing.T) {
	local, up := newABLATestNATS(t), newABLATestNATS(t)
	pub := msg.NewNATSPublisher(local, msg.DefaultCodecRegistry())
	for _, c := range [][2]string{{"ws1", "my-session"}, {"*", pwaDaemon}, {"ws1", ">"}} {
		if run, err := startPaneReplyRunner(pub, up, c[0], c[1], needsyou.NewWaits(), func(string) bool { return true }); err == nil {
			run.Stop()
			t.Errorf("started with workspace %q daemon %q", c[0], c[1])
		}
	}
}
