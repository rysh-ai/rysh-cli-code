// SPDX-License-Identifier: Apache-2.0

package teamapprove

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SHARED-PANES A3 (root out/shared-panes/DESIGN.md §8, TG-11 data): the
// bridge says when a together request is held after the local yes, and when
// that ends, for the app's share header only. The gate never reads it.

type held struct {
	pane, id string
	until    time.Time
	on       bool
}

func heldHarness(t *testing.T) (*harness, *[]held) {
	h, _ := togetherHarness(t)
	var got []held
	h.b.Held = func(pane, id string, until time.Time, on bool) {
		got = append(got, held{pane, id, until, on})
	}
	return h, &got
}

func TestTogetherHeldHook(t *testing.T) {
	ctx := context.Background()
	yes := func(id string) msg.MsgApprovalResponse {
		return msg.MsgApprovalResponse{RequestID: id, Decision: msg.DecisionYes}
	}

	// the local yes holds it; the watcher's answer ends it
	h, got := heldHarness(t)
	h.b.Request(ctx, "p1", together("r1", "x"))
	if len(*got) != 0 {
		t.Fatalf("held before any local answer: %+v", *got)
	}
	h.b.Local(ctx, yes("r1"))
	if len(*got) != 1 || !(*got)[0].on || (*got)[0].pane != "p1" || (*got)[0].id != "r1" {
		t.Fatalf("after the local yes: %+v, want one on for p1 r1", *got)
	}
	if want := h.now.Add(GateTimeout); !(*got)[0].until.Equal(want) {
		t.Errorf("until %v, want the gate timeout %v", (*got)[0].until, want)
	}
	b, _ := json.Marshal(Answer{RequestID: "r1", Decision: "approve", ApproverIDs: []string{"u-watcher"}})
	h.b.Remote(b)
	if n := len(*got); n != 2 || (*got)[1].on || (*got)[1].pane != "p1" || (*got)[1].id != "r1" {
		t.Fatalf("after the watcher's answer: %+v, want an off for p1 r1", *got)
	}

	// yes_always holds it too; a local No after it ends it
	h, got = heldHarness(t)
	h.b.Request(ctx, "p1", together("r2", "x"))
	h.b.Local(ctx, msg.MsgApprovalResponse{RequestID: "r2", Decision: msg.DecisionYesAlways})
	h.b.Local(ctx, msg.MsgApprovalResponse{RequestID: "r2", Decision: msg.DecisionNo})
	if len(*got) != 2 || !(*got)[0].on || (*got)[1].on || (*got)[1].id != "r2" {
		t.Errorf("yes_always then No: %+v, want on then off for r2", *got)
	}

	// the gate's timeout: the sweep ends it
	h, got = heldHarness(t)
	h.b.Request(ctx, "p1", together("r3", "x"))
	h.b.Local(ctx, yes("r3"))
	h.now = h.now.Add(GateTimeout + time.Second)
	h.b.Sweep(ctx)
	if len(*got) != 2 || (*got)[1].on || (*got)[1].id != "r3" {
		t.Errorf("after the sweep: %+v, want on then off for r3", *got)
	}

	// a request that is not together never calls it
	h, got = heldHarness(t)
	h.b.Request(ctx, "p1", destructive("r4", "x"))
	h.b.Local(ctx, yes("r4"))
	h.b.Request(ctx, "p1", destructive("r5", "x"))
	h.b.Remote(remote(t, "r5", "approve"))
	if len(*got) != 0 {
		t.Errorf("a team request called Held: %+v", *got)
	}
}
