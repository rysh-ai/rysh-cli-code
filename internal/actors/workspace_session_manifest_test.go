// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// session-persist RC-4: the session manifest is a second copy of the session
// outside JetStream. These pin its one rule — it only ever fills a gap — and
// that it can rebuild the layout it describes.

func withStartupManifest(t *testing.T, m *sessionManifest) {
	t.Helper()
	idx := m.panes()
	startupManifest.Store(&idx)
	t.Cleanup(func() { startupManifest.Store(nil) })
}

func oneTabManifest(panes ...manifestPane) *sessionManifest {
	return &sessionManifest{
		Version: manifestVersion, Session: "s1", ActiveTabID: "tab-b", ActivePaneID: "p2",
		Tabs: []manifestTab{
			{ID: "tab-a", Title: "root", Lanes: []manifestLane{
				{ID: "lane-1", Name: "roadmaps", Flex: 10, Stacks: []manifestStack{
					{ID: "grp-1", RowFlex: 7, Panes: panes},
					{ID: "grp-empty", RowFlex: 3},
				}},
			}},
			{ID: "tab-b", Title: "agentic-os", Lanes: []manifestLane{
				{ID: "lane-9", Flex: 5, Stacks: []manifestStack{{ID: "grp-9", RowFlex: 10, Panes: []manifestPane{{ID: "p9", Title: "calm-flea"}}}}},
			}},
		},
	}
}

func TestManifestHealFillsOnlyGaps(t *testing.T) {
	withStartupManifest(t, oneTabManifest(
		manifestPane{ID: "blank", GivenName: "rysh-roadmap", Meta: map[string]string{"agent.native": "1", "claude.session_id": goodSID}},
		manifestPane{ID: "named", GivenName: "old-name", Meta: map[string]string{"k": "from-manifest"}},
		manifestPane{ID: "partial", GivenName: "x", Meta: map[string]string{"deleted.later": "zombie", "k": "v"}},
	))

	blank := &PaneActor{id: "blank"}
	if !blank.healFromManifest() {
		t.Fatal("a pane restore left blank was not healed")
	}
	if blank.givenName != "rysh-roadmap" || blank.meta["claude.session_id"] != goodSID {
		t.Errorf("healed pane = %q %v", blank.givenName, blank.meta)
	}

	named := &PaneActor{id: "named", givenName: "renamed-since", meta: map[string]string{"k": "live"}}
	named.healFromManifest()
	if named.givenName != "renamed-since" || named.meta["k"] != "live" {
		t.Errorf("heal overrode values restore brought back: %q %v", named.givenName, named.meta)
	}

	// Meta that came back PARTIAL is the user's current meta, not a loss: a
	// key deleted since the manifest was written must not resurrect.
	partial := &PaneActor{id: "partial", givenName: "x", meta: map[string]string{"k": "v"}}
	partial.healFromManifest()
	if _, ok := partial.meta["deleted.later"]; ok {
		t.Error("heal resurrected a key into a pane whose meta came back")
	}

	unknown := &PaneActor{id: "not-in-manifest"}
	if unknown.healFromManifest() {
		t.Error("healed a pane the manifest does not know")
	}
}

func TestManifestRebuildsTheLayoutItDescribes(t *testing.T) {
	m := oneTabManifest(manifestPane{ID: "p1", Title: "classic-octopus", PaneType: "agents-board"}, manifestPane{ID: "p2", Title: "tender-marmot"})
	st := workspaceKVFromManifest(m)

	if len(st.Tabs) != 2 || st.Tabs[0].ID != "tab-a" || st.Tabs[1].ID != "tab-b" {
		t.Fatalf("tabs = %+v", st.Tabs)
	}
	if st.ActiveTab != 1 || st.ActivePaneID != "p2" {
		t.Errorf("active tab %d pane %q, want 1 / p2", st.ActiveTab, st.ActivePaneID)
	}
	lane := st.Tabs[0].Lanes[0]
	if lane.ID != "lane-1" || lane.Name != "roadmaps" || lane.Flex != 10 {
		t.Errorf("lane = %+v", lane)
	}
	if len(lane.PaneGroups) != 1 {
		t.Fatalf("an empty stack must not be rebuilt (a stack with no panes cannot exist): %d groups", len(lane.PaneGroups))
	}
	g := lane.PaneGroups[0]
	if g.ID != "grp-1" || len(g.PaneRefs) != 2 || g.PaneRefs[0].ID != "p1" || g.PaneRefs[1].ID != "p2" {
		t.Errorf("stack = %+v", g)
	}
	if g.PaneRefs[0].PaneType != "agents-board" || g.PaneRefs[0].Title != "classic-octopus" {
		t.Errorf("pane ref = %+v", g.PaneRefs[0])
	}
	if len(lane.GroupRowFlex) != 1 || lane.GroupRowFlex[0] != 7 {
		t.Errorf("row flex = %v, want [7]", lane.GroupRowFlex)
	}
}

func TestManifestCarriesAnUnreadPaneForward(t *testing.T) {
	prev := map[string]manifestPane{"p1": {ID: "p1", GivenName: "heymates-web", Meta: map[string]string{"agent.native": "1"}}}
	got := manifestPaneFor(domain.PaneSnapshot{ID: "p1", Title: "caring-lamprey", StateUnread: true}, prev)
	if got.GivenName != "heymates-web" || got.Meta["agent.native"] != "1" {
		t.Errorf("an unread pane's blank identity replaced its manifest entry: %+v", got)
	}
	got = manifestPaneFor(domain.PaneSnapshot{ID: "p1", Title: "caring-lamprey", GivenName: "renamed"}, prev)
	if got.GivenName != "renamed" {
		t.Errorf("a read pane must be written as it is now: %+v", got)
	}
}

func TestManifestFileRoundTripIsOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", manifestLatest)
	m := oneTabManifest(manifestPane{ID: "p1", GivenName: "n"})
	m.Cron = []*cron.Job{{ID: "j1", Name: "qa-d61-nightly", Schedule: "30 2 * * *", Enabled: true}}
	m.CronLoaded = true
	if err := writeManifestFile(path, m); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Fatalf("manifest mode = %v (%v), want 0600: it holds pane meta", fi.Mode().Perm(), err)
	}
	got, err := readManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.panes()["p1"].GivenName != "n" || len(got.Cron) != 1 || got.Cron[0].Name != "qa-d61-nightly" {
		t.Errorf("round trip lost data: %+v", got)
	}
	m.Version = manifestVersion + 1
	_ = writeManifestFile(path, m)
	if _, err := readManifest(path); err == nil {
		t.Error("a manifest of an unknown version was accepted")
	}
}

func TestCronHealsOnlyAnEmptyList(t *testing.T) {
	jobs := []*cron.Job{{ID: "j1", Name: "macbook-secrets-backup", Schedule: "@every 18h", Enabled: true}}
	w := &WorkspaceActor{cron: &cronScheduler{loaded: true}, bootManifest: &sessionManifest{Cron: jobs, CronLoaded: true}}
	w.healCronFromManifest()
	if len(w.cron.jobs) != 1 {
		t.Fatalf("an empty stored list was not healed: %d jobs", len(w.cron.jobs))
	}

	w = &WorkspaceActor{cron: &cronScheduler{loaded: true, jobs: []*cron.Job{{Name: "kept"}}}, bootManifest: &sessionManifest{Cron: jobs, CronLoaded: true}}
	w.healCronFromManifest()
	if len(w.cron.jobs) != 1 || w.cron.jobs[0].Name != "kept" {
		t.Errorf("a non-empty stored list was changed: %v", w.cron.jobs)
	}

	w = &WorkspaceActor{cron: &cronScheduler{loaded: true}, bootManifest: &sessionManifest{Cron: jobs, CronLoaded: false}}
	w.healCronFromManifest()
	if len(w.cron.jobs) != 0 {
		t.Error("healed from a manifest whose own cron list was never authoritative")
	}
}

func TestPlanRestore(t *testing.T) {
	m := oneTabManifest(
		manifestPane{ID: "p1", GivenName: "rysh-roadmap", Meta: map[string]string{"claude.session_id": goodSID, "agent.native": "1"}},
		manifestPane{ID: "p2", GivenName: "sales-roadmap", Meta: map[string]string{"k": "manifest"}},
		manifestPane{ID: "gone", GivenName: "closed-pane"},
	)
	m.Cron = []*cron.Job{{Name: "existing"}, {Name: "lost"}}
	live := map[string]restoreLivePane{
		"p1": {givenName: "", meta: map[string]string{"claude.session_id": "s-stale"}},
		"p2": {givenName: "tender-marmot", meta: map[string]string{"k": "live"}},
		"p9": {givenName: "calm-flea"},
	}
	taken := func(id, name string) bool { return name == "sales-roadmap" }
	have := func(n string) bool { return n == "existing" }

	plan := planRestore(m, live, taken, have, false)
	if plan.names["p1"] != "rysh-roadmap" {
		t.Errorf("an empty live name must be filled: %v", plan.names)
	}
	if _, ok := plan.names["p2"]; ok {
		t.Error("a live name was replaced without --force")
	}
	if plan.meta["p1"]["agent.native"] != "1" {
		t.Errorf("a missing meta key must be filled: %v", plan.meta)
	}
	if _, ok := plan.meta["p1"]["claude.session_id"]; ok {
		t.Error("a live meta value was replaced without --force")
	}
	if len(plan.missing) != 1 || plan.missing[0].ID != "gone" {
		t.Errorf("missing = %v", plan.missing)
	}
	if len(plan.cron) != 1 || plan.cron[0].Name != "lost" {
		t.Errorf("cron = %v", plan.cron)
	}

	forced := planRestore(m, live, taken, have, true)
	if forced.meta["p1"]["claude.session_id"] != goodSID || forced.meta["p2"]["k"] != "manifest" {
		t.Errorf("--force must replace differing values: %v", forced.meta)
	}
	if _, ok := forced.names["p2"]; ok || len(forced.skipped) != 1 {
		t.Errorf("a name taken in its lane must be skipped and reported: names=%v skipped=%v", forced.names, forced.skipped)
	}
}
