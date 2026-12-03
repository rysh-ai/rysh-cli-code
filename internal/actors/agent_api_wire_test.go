// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asynkron/protoactor-go/actor"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// SC-C3 (cli-core ask 5): with upstream.agent_api off the daemon never asks
// for a daemon id, never dials and never subscribes. A positive control shows
// the same seams are reached when it is on.
func TestAgentAPIOffNeverDialsOrSubscribes(t *testing.T) {
	var ids, dials atomic.Int32
	reached := make(chan struct{}, 4)
	oldDial, oldID := agentAPIDial, agentAPIDaemonID
	t.Cleanup(func() { agentAPIDial, agentAPIDaemonID = oldDial, oldID; SetAgentAPITools(nil) })
	agentAPIDaemonID = func(context.Context, config.UpstreamConfig, string, string, string) (string, bool) {
		ids.Add(1)
		return "0123456789abcdef0123456789abcdef", true
	}
	agentAPIDial = func(config.UpstreamConfig, string, ...nats.Option) (*nats.Conn, error) {
		dials.Add(1)
		reached <- struct{}{}
		return nil, errors.New("no server in this test")
	}
	sys := actor.NewActorSystem()
	actorFor := func(level string) *WorkspaceActor {
		cfg := config.Config{}
		cfg.Upstream.Enabled = true
		cfg.Upstream.Workspace = "ws1"
		cfg.Upstream.AgentAPI = level
		return &WorkspaceActor{cfg: cfg, actorSystem: sys, selfPID: actor.NewPID("local", "ws-test")}
	}
	SetAgentAPITools(func(AgentAPIGate) AgentAPIToolSet { return &fakeAgentTools{} })
	for _, off := range []string{"", "off", "write", "true"} {
		actorFor(off).startAgentAPI()
	}
	// On, but upstream off, or no tool set from cmd/rysh: still nothing.
	w := actorFor("steer")
	w.cfg.Upstream.Enabled = false
	w.startAgentAPI()
	SetAgentAPITools(nil)
	actorFor("read").startAgentAPI()
	time.Sleep(100 * time.Millisecond)
	if ids.Load() != 0 || dials.Load() != 0 {
		t.Fatalf("agent_api off: %d id lookups, %d dials; want none", ids.Load(), dials.Load())
	}
	// Positive control: on, with a tool set: the id is asked and the dial made.
	SetAgentAPITools(func(AgentAPIGate) AgentAPIToolSet { return &fakeAgentTools{} })
	actorFor("read").startAgentAPI()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("agent_api read: the runner never dialed (the seams are not the ones in use)")
	}
	if ids.Load() != 1 || dials.Load() != 1 {
		t.Fatalf("agent_api read: %d id lookups, %d dials; want 1 and 1", ids.Load(), dials.Load())
	}
	if s, ok := agentAPISubject("ws1", "0123456789abcdef0123456789abcdef"); !ok || s != "ws.ws1.agent_api.0123456789abcdef0123456789abcdef" {
		t.Fatalf("subject %q", s)
	}
	for _, bad := range [][2]string{{"ws.*", "0123456789abcdef0123456789abcdef"}, {"ws1", "*"}, {"ws1", ">"}, {"ws1", "short"}} {
		if _, ok := agentAPISubject(bad[0], bad[1]); ok {
			t.Errorf("subject for %v accepted", bad)
		}
	}
}
