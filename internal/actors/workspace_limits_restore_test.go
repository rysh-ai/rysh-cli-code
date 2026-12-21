// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"testing"

	"github.com/asynkron/protoactor-go/actor"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// PANE-CAP (founder session 2026-12-15): ##new pane answered "pane limit
// reached (31/30 on Free plan)" in a session running 99 panes. The pane
// counter is set once at start by initResourceCounts, which asked each
// restored tab for its layout over NATS right after spawning it; a tab that
// did not answer in time counted 0, so after a restart the counter held only
// the panes made since. A restored tab's panes are known from the layout it
// was restored from, without asking it.

// spawnOnlyCtx is the one actor.Context call restoreFromState makes: Spawn.
// The tabs are never started, so none answers a snapshot request.
type spawnOnlyCtx struct {
	actor.Context
	n int
}

func (c *spawnOnlyCtx) Spawn(*actor.Props) *actor.PID {
	c.n++
	return actor.NewPID("test", fmt.Sprintf("tab-%d", c.n))
}

// paneCapLayout is tabs tabs of lanes lanes of stacks stacks of panes panes.
func paneCapLayout(tabs, lanes, stacks, panes int) workspaceKV {
	var st workspaceKV
	for t := 0; t < tabs; t++ {
		tk := tabKV{ID: fmt.Sprintf("tab-%d", t), Title: fmt.Sprintf("tab-%d", t)}
		for l := 0; l < lanes; l++ {
			lk := laneKV{ID: fmt.Sprintf("t%d-l%d", t, l), Flex: 10}
			for s := 0; s < stacks; s++ {
				gk := paneGroupKV{ID: fmt.Sprintf("t%d-l%d-s%d", t, l, s)}
				for p := 0; p < panes; p++ {
					gk.PaneRefs = append(gk.PaneRefs, paneKV{ID: fmt.Sprintf("t%d-l%d-s%d-p%d", t, l, s, p)})
				}
				lk.PaneGroups = append(lk.PaneGroups, gk)
			}
			tk.Lanes = append(tk.Lanes, lk)
		}
		st.Tabs = append(st.Tabs, tk)
	}
	return st
}

func TestRestoredPanesAreCountedWhenTheTabsDoNotAnswer(t *testing.T) {
	nc := newABLATestNATS(t)
	w := &WorkspaceActor{
		pub:         msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry()),
		nc:          nc,
		usedAliases: map[string]struct{}{},
	}
	// 3 tabs x 3 lanes x 11 stacks x 1 pane = 99 panes, as in the founder
	// session; one tab with a stack of 3 checks stacked panes count too.
	st := paneCapLayout(3, 3, 11, 1)
	st.Tabs[2].Lanes[0].PaneGroups[0].PaneRefs = append(st.Tabs[2].Lanes[0].PaneGroups[0].PaneRefs,
		paneKV{ID: "extra-1"}, paneKV{ID: "extra-2"})
	ctx := &spawnOnlyCtx{}
	if !w.restoreFromState(ctx, st) {
		t.Fatal("restoreFromState returned false")
	}
	if ctx.n != 3 {
		t.Fatalf("spawned %d tabs, want 3", ctx.n)
	}

	w.initResourceCounts()

	if w.resCounts.panes != 101 {
		t.Errorf("resCounts.panes = %d after restoring 101 panes, want 101 (the tabs never answered their snapshot request)", w.resCounts.panes)
	}
}
