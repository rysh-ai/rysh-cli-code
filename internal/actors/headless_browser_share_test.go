// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asynkron/protoactor-go/actor"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

type shareFakeBrowser struct {
	dos    atomic.Int32
	closed atomic.Int32
}

func (f *shareFakeBrowser) Do(string, json.RawMessage) (json.RawMessage, string, error) {
	f.dos.Add(1)
	return json.RawMessage(`{"ok":true}`), "", nil
}
func (f *shareFakeBrowser) Close() { f.closed.Add(1) }

// Design 120 S1: when the pane already has a browser (the web pane a viewer
// watches), the headless agent executor drives THAT browser instead of
// launching its own; while a viewer holds control the agent's action is
// refused visibly; stopping the executor leaves the viewer's browser open.
func TestHeadlessActorDrivesThePaneBrowserAndHonoursControl(t *testing.T) {
	ns, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	defer ns.Shutdown()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded nats not ready")
	}
	nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(ns))
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	system := actor.NewActorSystem()

	const pane = "sharepane"
	reg := browserpane.New()
	fb := &shareFakeBrowser{}
	webLease, err := reg.Acquire(pane, "e2e", func() (browserpane.Browser, error) { return fb, nil })
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	resps := map[string]msg.MsgBrowserActionResponse{}
	sub, err := nc.Subscribe(msg.T("pane", pane, "browser", "response"), func(m *nats.Msg) {
		var env struct {
			TypeTag string          `json:"t"`
			Payload json.RawMessage `json:"p"`
		}
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != "MsgBrowserActionResponse" {
			return
		}
		var r msg.MsgBrowserActionResponse
		if json.Unmarshal(env.Payload, &r) == nil {
			mu.Lock()
			resps[r.RequestID] = r
			mu.Unlock()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()

	hb := NewHeadlessBrowserActor(pane, "e2e", "about:blank", t.TempDir(), pub, nc)
	hb.registry = reg
	hb.binPath = "/nonexistent/chromium" // a launch would fail: the test proves none happens
	pid := system.Root.Spawn(actor.PropsFromProducer(func() actor.Actor { return hb }))

	ask := func(id string) msg.MsgBrowserActionResponse {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			_ = pub.Send(msg.T("pane", pane, "browser", "request"), &msg.MsgBrowserActionRequest{RequestID: id, Action: "get_text"})
			time.Sleep(50 * time.Millisecond)
			mu.Lock()
			r, ok := resps[id]
			mu.Unlock()
			if ok {
				return r
			}
		}
		t.Fatalf("no response to %s", id)
		return msg.MsgBrowserActionResponse{}
	}

	if r := ask("r1"); !r.Success {
		t.Fatalf("agent action on the shared browser failed: %s", r.Error)
	}
	if fb.dos.Load() == 0 {
		t.Fatal("the agent action did not reach the pane's shared browser")
	}
	if !reg.HasAgentExecutor(pane) {
		t.Fatal("the running headless executor has not claimed the pane: the web server would answer too")
	}

	if err := reg.TakeControl(pane, "dev-a"); err != nil {
		t.Fatal(err)
	}
	before := fb.dos.Load()
	if r := ask("r2"); r.Success || !strings.Contains(r.Error, "user control") {
		t.Fatalf("agent action while a viewer holds control = success %v %q, want a visible refusal", r.Success, r.Error)
	}
	if fb.dos.Load() != before {
		t.Fatal("a refused agent action still reached the browser")
	}

	system.Root.Stop(pid)
	time.Sleep(200 * time.Millisecond)
	if fb.closed.Load() != 0 {
		t.Fatal("stopping the agent executor closed the viewer's browser")
	}
	if reg.HasAgentExecutor(pane) {
		t.Fatal("the stopped headless executor still claims the pane")
	}
	webLease.Release()
	if fb.closed.Load() != 1 {
		t.Fatalf("last holder released: closed=%d, want 1", fb.closed.Load())
	}
}
