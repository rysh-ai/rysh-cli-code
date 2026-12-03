// SPDX-License-Identifier: Apache-2.0

package main

// The race behind `rysh create -d` + `rysh script` timing out on a fresh,
// large repository: the session record is written before the workspace
// subscribes to its inbox, so a request sent in between is lost. In-process
// NATS only (DontListen + InProcessServer): no TCP.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// lateWorkspace starts a bus whose workspace answers ws.snapshot only after
// delay, as a daemon still in its bootstrap does.
func lateWorkspace(t *testing.T, delay time.Duration) *msg.NATSPublisher {
	t.Helper()
	ns, err := server.NewServer(&server.Options{DontListen: true, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	client, err := nats.Connect("", nats.InProcessServer(ns))
	if err != nil {
		t.Fatal(err)
	}
	daemon, err := nats.Connect("", nats.InProcessServer(ns))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); daemon.Close() })
	codecs := msg.DefaultCodecRegistry()
	timer := time.AfterFunc(delay, func() {
		_, _ = daemon.Subscribe(msg.T("ws", "snapshot"), func(m *nats.Msg) {
			var env msg.NATSEnvelope
			if json.Unmarshal(m.Data, &env) != nil || env.ReplyTo == "" {
				return
			}
			req := &msg.RequestEnvelope{ReplyTo: env.ReplyTo, NC: daemon, Codecs: codecs}
			_ = req.Reply(&msg.MsgWorkspaceSnapshotReply{Snapshot: domain.WorkspaceSnapshot{ActivePaneID: "p1"}})
		})
		_ = daemon.Flush()
	})
	t.Cleanup(func() { timer.Stop() })
	return msg.NewNATSPublisher(client, codecs)
}

func TestPollWorkspaceWaitsForALateInbox(t *testing.T) {
	msg.SetSessionPrefix("ready-test")
	pub := lateWorkspace(t, 2500*time.Millisecond)
	// What `rysh script` did: one request straight away. It is lost.
	if _, err := pub.Request(msg.T("ws", "snapshot"), &msg.MsgGetWorkspaceSnapshot{}, 500*time.Millisecond); err == nil {
		t.Fatal("the workspace answered before it subscribed; the test does not reproduce the race")
	}
	start := time.Now()
	if err := pollWorkspace(pub, "ready-test", 20*time.Second, nil); err != nil {
		t.Fatalf("pollWorkspace: %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("took %s", time.Since(start))
	}
}

func TestPollWorkspaceGivesUpAndReportsAnExit(t *testing.T) {
	msg.SetSessionPrefix("ready-test")
	pub := lateWorkspace(t, time.Hour)
	if err := pollWorkspace(pub, "ready-test", 3*time.Second, nil); err == nil {
		t.Error("no error for a workspace that never answered")
	}
	exited := make(chan struct{})
	close(exited)
	start := time.Now()
	if err := pollWorkspace(pub, "ready-test", time.Minute, exited); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("an exited daemon: err=%v after %s", err, time.Since(start))
	}
}
