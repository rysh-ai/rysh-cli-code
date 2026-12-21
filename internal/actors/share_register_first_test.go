// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// SHARE-REG-1 (desktop 2026-12-05, ART-SHARE dev check): the server's proxy lets
// a key SUB a share's owner-only leaves (.fs, .buffer, .command, .comment) only
// once the share has a registrant (rysh-server internal/nats/share_owner_scope.go
// ownerSubRefusal, ledger 106 R7-A). The refusal is asynchronous, so a share
// that subscribed those leaves before the server accepted its share.register
// believes it is serving and answers nothing: member file and artifact reads
// get 503 and an artifact publish gets not_found. On a first connect the share
// must register, wait for the server's ok, and only then subscribe.

const regFirstWS = "ws-reg-first"

// fakeShareRegistry stands in for the server's share.register handler: it
// records which owner-only leaves already had a responder when the register was
// accepted (the database write the proxy's ownerOf later reads).
type fakeShareRegistry struct {
	mu        sync.Mutex
	registers int
	early     []string // owner leaves answered before the first register was accepted (.fs probed)
}

func startFakeShareRegistry(t *testing.T, srv, probe *nats.Conn, shareID string, reply bool) *fakeShareRegistry {
	t.Helper()
	r := &fakeShareRegistry{}
	sub, err := srv.Subscribe("ws."+regFirstWS+".share.register", func(m *nats.Msg) {
		var req struct {
			ShareID string `json:"share_id"`
		}
		_ = json.Unmarshal(m.Data, &req)
		if req.ShareID != shareID {
			return
		}
		// The server takes a moment to write the record; a share that does not
		// wait subscribes during it.
		time.Sleep(150 * time.Millisecond)
		r.mu.Lock()
		first := r.registers == 0
		r.mu.Unlock()
		// The register counts only once the probe is recorded, so a test that
		// waits for it reads the probe's answer. Only .fs is probed: the
		// .buffer handler reads the local workspace this test has none of.
		var early []string
		if first {
			_, err := probe.Request("ws."+regFirstWS+".share."+shareID+".fs", []byte(`{}`), 300*time.Millisecond)
			if !errors.Is(err, nats.ErrNoResponders) {
				early = append(early, "fs")
			}
		}
		r.mu.Lock()
		if first {
			r.early = early
		}
		r.registers++
		r.mu.Unlock()
		if reply && m.Reply != "" {
			_ = m.Respond([]byte(`{"status":"ok","share_id":"` + shareID + `"}`))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	_ = srv.Flush()
	return r
}

func newRegFirstShare(t *testing.T, shareID string, dial func(config.UpstreamConfig, string, ...nats.Option) (*nats.Conn, error)) *UpstreamShareActor {
	t.Helper()
	cfg := config.UpstreamConfig{Enabled: true, URL: "http://upstream.test", Workspace: regFirstWS, APIKey: "test-key"}
	u := NewUpstreamShareActor(shareID, "pane", "pane-1", "", "view", "s", cfg, nil, nil, nil, t.TempDir(), false, nil, false, nil)
	u.dial = func(_ string, opts ...nats.Option) (*nats.Conn, error) { return dial(cfg, "", opts...) }
	t.Cleanup(func() {
		if u.remoteNC != nil {
			u.remoteNC.Close()
		}
	})
	return u
}

// startShare runs what *actor.Started does for the remote half: connect, then
// register if connected.
func startShare(u *UpstreamShareActor) {
	u.connectRemote()
	if u.connected {
		u.registerShare()
	}
}

func TestShareFirstConnect_RegistersBeforeOwnerSubjects(t *testing.T) {
	const shareID = "5a1e0000-0000-4000-8000-000000000001"
	dial, srv := startForgeBroker(t)
	probe, err := dial(config.UpstreamConfig{}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(probe.Close)
	reg := startFakeShareRegistry(t, srv, probe, shareID, true)
	u := newRegFirstShare(t, shareID, dial)

	startShare(u)
	if !u.connected {
		t.Fatal("the share did not connect to the test broker")
	}
	// A share that does not wait has already returned; give its register the
	// time the fake server takes to record it.
	var n int
	var early []string
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		reg.mu.Lock()
		n, early = reg.registers, reg.early
		reg.mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
	}
	if n == 0 {
		t.Fatal("the share never sent share.register")
	}
	if len(early) != 0 {
		t.Fatalf("owner-only leaves %v were subscribed before the server accepted share.register; the proxy refuses them and the share answers no file or artifact read", early)
	}
	if _, err := probe.Request("ws."+regFirstWS+".share."+shareID+".fs", []byte(`{}`), time.Second); errors.Is(err, nats.ErrNoResponders) {
		t.Fatal("after the register was accepted the share still does not answer .fs")
	}
}

// An older server answers no reply on share.register: the share still
// subscribes after a bounded wait, as before.
func TestShareFirstConnect_OlderServerWithoutReplyStillServes(t *testing.T) {
	const shareID = "5a1e0000-0000-4000-8000-000000000002"
	dial, srv := startForgeBroker(t)
	probe, err := dial(config.UpstreamConfig{}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(probe.Close)
	startFakeShareRegistry(t, srv, probe, shareID, false)
	u := newRegFirstShare(t, shareID, dial)

	done := make(chan struct{})
	go func() { startShare(u); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the share hung waiting for a register reply an older server never sends")
	}
	if _, err := probe.Request("ws."+regFirstWS+".share."+shareID+".fs", []byte(`{}`), time.Second); errors.Is(err, nats.ErrNoResponders) {
		t.Fatal("with no register reply the share never subscribed .fs")
	}
}
