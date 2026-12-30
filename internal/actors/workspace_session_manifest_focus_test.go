// SPDX-License-Identifier: Apache-2.0

package actors

import "testing"

// SCALE-50 b, daemontest TestSessionRebuiltWhenItsStoreIsLost: a layout rebuilt
// from the session manifest lost the focus. The manifest names the active pane,
// but the rebuilt tab/lane/stack kept their zero indexes, so the tab restored
// its first lane's first pane, reported it (tabReadyMsg), and the workspace
// adopted it over the pane the manifest named.

// focusManifest: tab-1 has lane-1 [s1: b] [s2: c] and lane-2 [s3: d] [s4: e f];
// tab-2 has lane-1 [s5: g].
func focusManifest(active string) *sessionManifest {
	stack := func(id string, panes ...string) manifestStack {
		s := manifestStack{ID: id, RowFlex: 10}
		for _, p := range panes {
			s.Panes = append(s.Panes, manifestPane{ID: p, Title: p})
		}
		return s
	}
	return &sessionManifest{
		ActiveTabID:  "tab-1",
		ActivePaneID: active,
		Tabs: []manifestTab{
			{ID: "tab-1", Title: "tab-1", Lanes: []manifestLane{
				{ID: "l1", Flex: 10, Stacks: []manifestStack{stack("s1", "b"), stack("s2", "c")}},
				{ID: "l2", Flex: 10, Stacks: []manifestStack{stack("s3", "d"), stack("s4", "e", "f")}},
			}},
			{ID: "tab-2", Title: "tab-2", Lanes: []manifestLane{
				{ID: "l3", Flex: 10, Stacks: []manifestStack{stack("s5", "g")}},
			}},
		},
	}
}

// restoredActivePane is the pane a TabActor restored from tk reports as active
// (doRestoreFromKV + the Started report), without spawning actors.
func restoredActivePane(tk tabKV) string {
	if tk.ActiveLane < 0 || tk.ActiveLane >= len(tk.Lanes) {
		return ""
	}
	l := tk.Lanes[tk.ActiveLane]
	if l.ActiveGroup < 0 || l.ActiveGroup >= len(l.PaneGroups) {
		return ""
	}
	g := l.PaneGroups[l.ActiveGroup]
	if g.ActivePane < 0 || g.ActivePane >= len(g.PaneRefs) {
		return ""
	}
	return g.PaneRefs[g.ActivePane].ID
}

func TestManifestRebuildKeepsTheFocusedPane(t *testing.T) {
	for _, active := range []string{"b", "c", "d", "e", "f"} {
		st := workspaceKVFromManifest(focusManifest(active))
		if st.ActivePaneID != active {
			t.Fatalf("active %s: workspace active pane %q", active, st.ActivePaneID)
		}
		if got := restoredActivePane(st.Tabs[0]); got != active {
			t.Errorf("active %s: the rebuilt tab restores %q as its active pane, want %q (the manifest's)", active, got, active)
		}
	}
}

func TestManifestRebuildWithAnUnknownActivePaneChangesNoFocus(t *testing.T) {
	for _, active := range []string{"", "gone"} {
		st := workspaceKVFromManifest(focusManifest(active))
		for _, tk := range st.Tabs {
			if tk.ActiveLane != 0 {
				t.Errorf("active %q: tab %s active lane %d, want 0", active, tk.ID, tk.ActiveLane)
			}
			for _, l := range tk.Lanes {
				if l.ActiveGroup != 0 {
					t.Errorf("active %q: lane %s active group %d, want 0", active, l.ID, l.ActiveGroup)
				}
				for _, g := range l.PaneGroups {
					if g.ActivePane != 0 {
						t.Errorf("active %q: stack %s active pane %d, want 0", active, g.ID, g.ActivePane)
					}
				}
			}
		}
	}
}
