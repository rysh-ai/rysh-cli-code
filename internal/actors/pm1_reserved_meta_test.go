// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
	"time"

	"github.com/asynkron/protoactor-go/actor"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// security-lead ledger 335 (PM-1/PM-2): MsgPaneSetMeta reaches the pane over
// the session bus, so anyone holding the bus credential could write the keys
// `##pane meta` refuses (agent.sandbox*, the agent profile). The pane — the sink — now refuses them unless the
// daemon's own command path granted that exact write in-process.

// pm1ReservedKeys covers every key family metaKeyReserved reserves.
var pm1ReservedKeys = []string{
	"agent.sandbox",
	"agent.sandbox_rysh_dir",
	"agent.sandbox.anything",
	domain.PaneMetaAgentTools,
	domain.PaneMetaAgentPromptFile,
	// PM-3d: the usage-limit resume choice, set only by ##limit resume.
	domain.PaneMetaUsageLimitResume,
	domain.PaneMetaUsageLimitResumeText,
	// G3b (PM-1b): the approve status only ##review approve writes.
	"review.pr_url",
	// Design 139 r4 (row 15847 MED-1): the reviewer mark only ##review pr writes.
	"review.pr",
	"review.approve.state",
	"review.approve.detail",
	"review.approve.anything",
}

var pm1FreeKeys = []string{"task", "board.id", "review.base", "reviewer", "agent.kind", "agent.args", "sandbox"}

// metaSinkHost runs a PaneActor's real Receive for MsgPaneSetMeta; a
// metaSinkFlush answers once every write before it has been handled.
type metaSinkHost struct{ p *PaneActor }

type metaSinkFlush struct{}

func (h *metaSinkHost) Receive(ctx actor.Context) {
	switch ctx.Message().(type) {
	case *msg.MsgPaneSetMeta:
		h.p.Receive(ctx)
	case *metaSinkFlush:
		ctx.Respond(true)
	}
}

// sinkMeta delivers each write through PaneActor.Receive and returns the
// pane's meta once the actor has drained its mailbox.
func sinkMeta(t *testing.T, p *PaneActor, writes ...*msg.MsgPaneSetMeta) map[string]string {
	t.Helper()
	sys := actor.NewActorSystem()
	pid := sys.Root.Spawn(actor.PropsFromProducer(func() actor.Actor { return &metaSinkHost{p: p} }))
	for _, m := range writes {
		sys.Root.Send(pid, m)
	}
	// The mailbox is FIFO for user messages: the answer means every write
	// above was handled. (A Stop is a system message and would jump ahead.)
	if _, err := sys.Root.RequestFuture(pid, &metaSinkFlush{}, 5*time.Second).Result(); err != nil {
		t.Fatal(err)
	}
	sys.Root.Stop(pid)
	return p.metaCopy()
}

// PM-2: one list. The command path and the sink refuse exactly the same keys.
func TestPM2SinkAndCommandPathShareOneList(t *testing.T) {
	for _, k := range pm1ReservedKeys {
		if metaKeyReserved(k) == "" {
			t.Errorf("##pane meta does not reserve %q", k)
		}
		got := sinkMeta(t, &PaneActor{id: "pm2-" + k}, &msg.MsgPaneSetMeta{Key: k, Value: "x"})
		if _, ok := got[k]; ok {
			t.Errorf("the pane applied reserved key %q from the bus", k)
		}
	}
	for _, k := range pm1FreeKeys {
		if why := metaKeyReserved(k); why != "" {
			t.Errorf("##pane meta reserves %q, which is free: %s", k, why)
		}
		got := sinkMeta(t, &PaneActor{id: "pm2-free-" + k}, &msg.MsgPaneSetMeta{Key: k, Value: "x"})
		if got[k] != "x" {
			t.Errorf("the pane refused free key %q", k)
		}
	}
}

// A reserved key cannot be DELETED over the bus either (an empty value is the
// delete): that would drop a pane's sandbox.
func TestPM1BusCannotDeleteAReservedKey(t *testing.T) {
	p := &PaneActor{id: "pm1-del", meta: map[string]string{"agent.sandbox": "strict", domain.PaneMetaAgentTools: "family_reply"}}
	got := sinkMeta(t, p, &msg.MsgPaneSetMeta{Key: "agent.sandbox"}, &msg.MsgPaneSetMeta{Key: domain.PaneMetaAgentTools})
	if got["agent.sandbox"] != "strict" || got[domain.PaneMetaAgentTools] != "family_reply" {
		t.Fatalf("a bus message deleted reserved keys: %v", got)
	}
}

// The daemon's own command path grants the exact write in-process; the grant
// is spent on use, so the same message replayed from the bus is refused.
func TestPM1GrantedWriteAppliesOnceAndReplayIsRefused(t *testing.T) {
	p := &PaneActor{id: "pm1-grant"}
	grantReservedPaneMeta("pm1-grant", "agent.sandbox", "strict")
	if got := sinkMeta(t, p, &msg.MsgPaneSetMeta{Key: "agent.sandbox", Value: "strict"}); got["agent.sandbox"] != "strict" {
		t.Fatalf("a granted write was refused: %v", got)
	}
	// A value the grant did not name.
	if got := sinkMeta(t, p, &msg.MsgPaneSetMeta{Key: "agent.sandbox", Value: "loose"}); got["agent.sandbox"] != "strict" {
		t.Fatalf("an ungranted value replaced a granted one: %v", got)
	}
	// A granted delete applies once; the same delete replayed is refused.
	grantReservedPaneMeta("pm1-grant", "agent.sandbox", "")
	if got := sinkMeta(t, p, &msg.MsgPaneSetMeta{Key: "agent.sandbox"}); got["agent.sandbox"] != "" {
		t.Fatalf("a granted delete was refused: %v", got)
	}
	p.meta = map[string]string{"agent.sandbox": "strict"}
	if got := sinkMeta(t, p, &msg.MsgPaneSetMeta{Key: "agent.sandbox"}); got["agent.sandbox"] != "strict" {
		t.Fatalf("a replayed delete used a spent grant: %v", got)
	}
	// A grant names its pane: it does not open another pane.
	grantReservedPaneMeta("pm1-grant", domain.PaneMetaAgentTools, "a")
	if got := sinkMeta(t, &PaneActor{id: "pm1-other"}, &msg.MsgPaneSetMeta{Key: domain.PaneMetaAgentTools, Value: "a"}); got[domain.PaneMetaAgentTools] != "" {
		t.Fatalf("a grant for one pane opened another: %v", got)
	}
}

// A grant that is never used does not stay open.
func TestPM1GrantExpires(t *testing.T) {
	old := reservedMetaGrantTTL
	reservedMetaGrantTTL = 20 * time.Millisecond
	t.Cleanup(func() { reservedMetaGrantTTL = old })
	grantReservedPaneMeta("pm1-ttl", "agent.sandbox", "strict")
	time.Sleep(60 * time.Millisecond)
	if got := sinkMeta(t, &PaneActor{id: "pm1-ttl"}, &msg.MsgPaneSetMeta{Key: "agent.sandbox", Value: "strict"}); got["agent.sandbox"] != "" {
		t.Fatalf("an expired grant was used: %v", got)
	}
}

// Birth meta (MsgTabCreatePaneGroupInLane.Meta / MsgLaneCreatePaneGroup.Meta)
// is the other way in from the bus: reserved keys are dropped there.
func TestPM1BirthMetaDropsReservedKeys(t *testing.T) {
	pa := &PaneActor{id: "pm1-birth"}
	born := map[string]string{"board.id": "b1"}
	for _, k := range pm1ReservedKeys {
		born[k] = "x"
	}
	applyBirthMeta(pa, born)
	for _, k := range pm1ReservedKeys {
		if _, ok := pa.meta[k]; ok {
			t.Errorf("a pane was born with reserved key %q", k)
		}
	}
	if pa.meta["board.id"] != "b1" {
		t.Fatalf("birth meta lost a free key: %v", pa.meta)
	}
}

// PM-1a: ##rysh restore (and the start-up heal) never write a reserved key
// from a file. The reviewer mark is the one reserved key here that comes back
// when well formed, as the session ids and the Boat link do (design 139 N-5,
// TestRestoreKeepsTheReviewerMark): a bad mark is refused.
func TestPM1aRestoreSkipsEveryReservedKey(t *testing.T) {
	for _, k := range pm1ReservedKeys {
		if k == reviewMetaPR {
			if ok, why := restorableMeta(k, "x"); ok || !strings.Contains(why, "not a well-formed reviewer mark") {
				t.Errorf("restore would write a bad reviewer mark (ok=%v, why=%q)", ok, why)
			}
			continue
		}
		if ok, why := restorableMeta(k, "x"); ok || !strings.Contains(why, "never by a file") {
			t.Errorf("restore would write reserved key %q (ok=%v, why=%q)", k, ok, why)
		}
	}
	for _, k := range pm1FreeKeys {
		if ok, why := restorableMeta(k, "x"); !ok {
			t.Errorf("restore refuses free key %q: %s", k, why)
		}
	}
}
