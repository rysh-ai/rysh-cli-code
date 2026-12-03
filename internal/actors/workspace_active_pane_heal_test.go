// SPDX-License-Identifier: Apache-2.0

package actors

// QA-38 (video story 045): after Ctrl+P n under load the TUI kept the focus on
// the original pane. The workspace's activePaneID is refreshed by
// syncActivePane, a 1 s request to the tab; while the tab is busy creating the
// lane that request times out, syncActivePane returns, and activePaneID keeps
// the old pane: every snapshot then serves it (reproduced 2026-11-12, root
// cli-core-worker out/cli-core/qa38-2026-11-12/). The tab's own snapshot carries
// its true active pane, so collectSnapshot heals activePaneID from it.

import (
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// twoPaneTab is a tab with panes a and b in two lanes, active = active.
func twoPaneTab(tabID, a, b, active string) domain.TabSnapshot {
	lane := func(p string) domain.LaneSnapshot {
		return domain.LaneSnapshot{ID: "lane-" + p, PaneGroups: []domain.PaneGroupSnapshot{{ID: "grp-" + p, Panes: []domain.PaneSnapshot{{ID: p}}}}}
	}
	return domain.TabSnapshot{ID: tabID, ActivePaneID: active, Lanes: []domain.LaneSnapshot{lane(a), lane(b)}}
}

func TestActivePaneHealsFromTheCurrentTab(t *testing.T) {
	newWS := func(active string) *WorkspaceActor {
		return &WorkspaceActor{tabs: []*tabInfo{{id: "A"}, {id: "B"}}, activeTabIdx: 0, activePaneID: active}
	}
	for _, tc := range []struct {
		name  string
		ws    *WorkspaceActor
		tabs  []domain.TabSnapshot
		want  string
		since string
	}{
		{"the tab moved to the new lane; the sync was lost", newWS("p-old"),
			[]domain.TabSnapshot{twoPaneTab("A", "p-old", "p-new", "p-new"), oneTab("B", "pB")}, "p-new", "heal"},
		{"no active pane known yet", newWS(""),
			[]domain.TabSnapshot{twoPaneTab("A", "p-old", "p-new", "p-new"), oneTab("B", "pB")}, "p-new", "heal"},
		{"already in step", newWS("p-new"),
			[]domain.TabSnapshot{twoPaneTab("A", "p-old", "p-new", "p-new")}, "p-new", "keep"},
		{"the current tab did not answer", newWS("p-old"),
			[]domain.TabSnapshot{{ID: "A", Partial: true, ActivePaneID: "p-new"}}, "p-old", "keep"},
		{"the tab names no active pane", newWS("p-old"),
			[]domain.TabSnapshot{twoPaneTab("A", "p-old", "p-new", "")}, "p-old", "keep"},
		{"the tab's active pane is not in its own layout", newWS("p-old"),
			[]domain.TabSnapshot{twoPaneTab("A", "p-old", "p-new", "ghost")}, "p-old", "keep"},
		{"another tab's active pane never counts", newWS("p-old"),
			[]domain.TabSnapshot{twoPaneTab("A", "p-old", "p-new", "p-old"), twoPaneTab("B", "pB", "pC", "pC")}, "p-old", "keep"},
	} {
		tc.ws.reconcileActivePaneFromSnapshots(tc.tabs)
		if tc.ws.activePaneID != tc.want {
			t.Errorf("%s: activePaneID = %q, want %q (%s)", tc.name, tc.ws.activePaneID, tc.want, tc.since)
		}
	}

	// A mirror tab selection is never touched.
	w := &WorkspaceActor{tabs: []*tabInfo{{id: "A"}}, mirrorTabs: []*mirrorTab{{shareID: "s"}}, activeTabIdx: 1, activePaneID: "p-old"}
	w.reconcileActivePaneFromSnapshots([]domain.TabSnapshot{twoPaneTab("A", "p-old", "p-new", "p-new")})
	if w.activePaneID != "p-old" {
		t.Errorf("mirror active: activePaneID = %q, want p-old", w.activePaneID)
	}
}
