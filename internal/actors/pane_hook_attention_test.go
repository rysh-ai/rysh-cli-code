// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/asynkron/protoactor-go/actor"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/bridge"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SH-1 C2e (UK-4; T2 3496/3507 via 5b62aedb 17107/17110): `rysh hook emit`
// publishes pane.<id>.hookattention {pane_id, raised, at} for a bridged
// claude pane's own permission prompt. The pane takes it as a fourth source
// beside the screen match, a held approval and ask_user: a raise reads
// attention prompt; a clear drops only that source (never what the screen or
// a held request says), and a clear sent before the current raise is dropped
// (HC-4). These tests publish the raw envelope the hook sends and read the
// live snapshot on the actor's own goroutine.

// hookHost runs a bare PaneActor behind the NATS bridge, the way the pane
// takes bus messages, without starting a PTY.
type hookHost struct {
	p      *PaneActor
	nc     *nats.Conn
	codecs *msg.CodecRegistry
}

type hookHostSnapshot struct{}

// hookHostDo runs f on the actor goroutine.
type hookHostDo struct{ f func(p *PaneActor) }

func (h *hookHost) Receive(ctx actor.Context) {
	switch m := ctx.Message().(type) {
	case *actor.Started:
		br := bridge.New(h.nc, ctx.Self(), ctx.ActorSystem(), h.codecs)
		br.SetPaneID(h.p.id)
		_ = br.AddSubject(msg.T("pane", h.p.id, "hookattention"))
	case *actor.Stopping, *actor.Stopped, *actor.Restarting:
	case *hookHostSnapshot:
		ctx.Respond(h.p.buildSnapshot(false, false, false))
	case *hookHostDo:
		m.f(h.p)
		ctx.Respond(true)
	default:
		h.p.Receive(ctx)
	}
}

type hookRig struct {
	t   *testing.T
	nc  *nats.Conn
	sys *actor.ActorSystem
	pid *actor.PID
	id  string
}

func newHookRig(t *testing.T) *hookRig {
	t.Helper()
	nc := startInProcessNATS(t)
	codecs := msg.DefaultCodecRegistry()
	p := &PaneActor{id: "hook-pane", pub: msg.NewNATSPublisher(nc, codecs)}
	sys := actor.NewActorSystem()
	pid := sys.Root.Spawn(actor.PropsFromProducer(func() actor.Actor { return &hookHost{p: p, nc: nc, codecs: codecs} }))
	t.Cleanup(func() { sys.Root.Stop(pid) })
	r := &hookRig{t: t, nc: nc, sys: sys, pid: pid, id: p.id}
	r.do(func(*PaneActor) {}) // the bridge is subscribed once Started ran
	_ = nc.Flush()
	return r
}

func (r *hookRig) do(f func(p *PaneActor)) {
	r.t.Helper()
	if _, err := r.sys.Root.RequestFuture(r.pid, &hookHostDo{f: f}, 5*time.Second).Result(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *hookRig) attention() string {
	r.t.Helper()
	v, err := r.sys.Root.RequestFuture(r.pid, &hookHostSnapshot{}, 5*time.Second).Result()
	if err != nil {
		r.t.Fatal(err)
	}
	got, _ := snapKey(r.t, v.(domain.PaneSnapshot), "attention")
	return got
}

// send publishes the hook's message for pane with raised and at.
func (r *hookRig) send(pane string, raised bool, at int64) {
	r.t.Helper()
	p, _ := json.Marshal(map[string]any{"pane_id": pane, "raised": raised, "at": at})
	data, _ := json.Marshal(map[string]any{"t": "MsgPaneHookAttention", "p": json.RawMessage(p)})
	if err := r.nc.Publish(msg.T("pane", r.id, "hookattention"), data); err != nil {
		r.t.Fatal(err)
	}
	if err := r.nc.Flush(); err != nil {
		r.t.Fatal(err)
	}
}

// waitAttention waits up to 2 s for the live snapshot to say want.
func (r *hookRig) waitAttention(want, what string) {
	r.t.Helper()
	got := ""
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got = r.attention(); got == want {
			return
		}
	}
	r.t.Fatalf("%s: attention %q, want %q", what, got, want)
}

// holdAttention wants the live snapshot to keep saying want for 300 ms.
func (r *hookRig) holdAttention(want, what string) {
	r.t.Helper()
	for deadline := time.Now().Add(300 * time.Millisecond); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got := r.attention(); got != want {
			r.t.Fatalf("%s: attention %q, want it to stay %q", what, got, want)
		}
	}
}

func TestHookAttentionRaisesAndClearsThePane(t *testing.T) {
	r := newHookRig(t)
	r.waitAttention("none", "a quiet pane")
	now := time.Now().UnixMilli()
	r.send(r.id, true, now)
	r.waitAttention(domain.AttentionReasonPrompt, "the hook said claude shows a permission prompt")
	r.send(r.id, false, now+1)
	r.waitAttention("none", "the hook said the turn moved on")
}

// HC-4: a clear sent before the current raise is an old one (two hook
// processes can reach the bus out of order) and changes nothing.
func TestHookAttentionDropsAClearOlderThanTheRaise(t *testing.T) {
	r := newHookRig(t)
	now := time.Now().UnixMilli()
	r.send(r.id, true, now)
	r.waitAttention(domain.AttentionReasonPrompt, "the raise")
	r.send(r.id, false, now-1000)
	r.holdAttention(domain.AttentionReasonPrompt, "a clear sent 1 s before the raise")
	r.send(r.id, false, now)
	r.holdAttention(domain.AttentionReasonPrompt, "a clear sent at the raise's own time")
	r.send(r.id, false, now+1)
	r.waitAttention("none", "a clear sent after the raise")
}

// A hook clear drops only the hook's own raise: a prompt seen on screen and a
// held approval stay.
func TestHookAttentionClearLeavesOtherSources(t *testing.T) {
	r := newHookRig(t)
	now := time.Now().UnixMilli()
	r.send(r.id, true, now)
	r.waitAttention(domain.AttentionReasonPrompt, "the hook raise")
	r.do(func(p *PaneActor) { p.applyPromptAttention(true) })
	r.send(r.id, false, now+1)
	r.holdAttention(domain.AttentionReasonPrompt, "a hook clear while the screen shows a prompt")
	r.do(func(p *PaneActor) { p.applyPromptAttention(false) })
	r.waitAttention("none", "the screen prompt answered, the hook raise cleared")

	r.send(r.id, true, now+2)
	r.waitAttention(domain.AttentionReasonPrompt, "a second hook raise")
	r.do(func(p *PaneActor) {
		p.noteApprovalRequest(&msg.MsgApprovalRequest{RequestID: "req-c2e", ToolCallID: "call-c2e", Type: msg.ApprovalTypeDestructive, Description: "Bash"})
	})
	r.send(r.id, false, now+3)
	r.holdAttention(domain.AttentionReasonApproval, "a hook clear while a tool call is held")
	r.do(func(p *PaneActor) {
		p.noteApprovalResponse(&msg.MsgApprovalResponse{RequestID: "req-c2e", Decision: msg.DecisionNo})
	})
	r.waitAttention("none", "the held call answered")
}

// A message naming another pane is not this pane's.
func TestHookAttentionIgnoresAnotherPanesMessage(t *testing.T) {
	r := newHookRig(t)
	now := time.Now().UnixMilli()
	r.send("other-pane", true, now)
	r.holdAttention("none", "a raise naming another pane")
	r.send(r.id, true, now+1)
	r.waitAttention(domain.AttentionReasonPrompt, "a raise naming this pane")
	r.send("other-pane", false, now+2)
	r.holdAttention(domain.AttentionReasonPrompt, "a clear naming another pane")
}

// C2E-1 (5b62aedb 17119): a message stamped far ahead of the pane's clock is
// dropped; taken, it would make every later hook message look old.
func TestHookAttentionDropsAFarFutureMessage(t *testing.T) {
	r := newHookRig(t)
	now := time.Now().UnixMilli()
	r.send(r.id, true, now+time.Hour.Milliseconds())
	r.holdAttention("none", "a raise stamped an hour ahead")
	r.send(r.id, true, now)
	r.waitAttention(domain.AttentionReasonPrompt, "a raise stamped now, after one stamped an hour ahead")
}

// C2E-1: when claude leaves the foreground the next claude's hooks start a new
// clock, so a raise stamped before the last one taken is not dropped then.
func TestHookAttentionNewClaudeStartsAFreshClock(t *testing.T) {
	r := newHookRig(t)
	now := time.Now().UnixMilli()
	r.send(r.id, true, now+2000)
	r.waitAttention(domain.AttentionReasonPrompt, "the first claude's raise")
	r.sys.Root.Send(r.pid, &paneHookClearMsg{})
	r.waitAttention("none", "the first claude left the foreground")
	r.send(r.id, true, now)
	r.waitAttention(domain.AttentionReasonPrompt, "the next claude's raise, stamped before the first claude's")
}

// C2E-2 (T2 3513 via 5b62aedb 17120): every raise is taken whatever its time;
// only a clear is held to the time order. A raise stamped before a clear that
// was taken still raises: failing closed beats a late screen read.
func TestHookAttentionTakesARaiseStampedBeforeAClear(t *testing.T) {
	r := newHookRig(t)
	now := time.Now().UnixMilli()
	r.send(r.id, true, now)
	r.waitAttention(domain.AttentionReasonPrompt, "the raise")
	r.send(r.id, false, now+3000)
	r.waitAttention("none", "a clear stamped 3 s later")
	r.send(r.id, true, now+1)
	r.waitAttention(domain.AttentionReasonPrompt, "a raise stamped before the clear, sent after it")
}

// C2E-2: a clear stamped far ahead of the pane's clock is dropped like a raise.
func TestHookAttentionDropsAFarFutureClear(t *testing.T) {
	r := newHookRig(t)
	now := time.Now().UnixMilli()
	r.send(r.id, true, now)
	r.waitAttention(domain.AttentionReasonPrompt, "the raise")
	r.send(r.id, false, now+time.Hour.Milliseconds())
	r.holdAttention(domain.AttentionReasonPrompt, "a clear stamped an hour ahead")
}
