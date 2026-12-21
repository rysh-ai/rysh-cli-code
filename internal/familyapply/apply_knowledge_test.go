// SPDX-License-Identifier: Apache-2.0

package familyapply

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// A hosted avatar's allow-list is the family tools plus its own kind's
// heymates knowledge tools (rysh-shared knowledge; the server's
// hostedToolsFor builds the same list): derived here from the manifest's
// kind, never taken from the manifest. Retired panes stay family-only.

func TestToolsFor(t *testing.T) {
	for kind, want := range map[string]string{
		"cook":      "family_ask,family_reply,family_status,find_recipe,get_recipe,show_image,ask_choice,cook_with_me",
		"pets":      "family_ask,family_reply,family_status,pet_care,show_picture,find_guide,get_guide,show_me",
		"films":     "family_ask,family_reply,family_status,suggest_titles,trends,show_picture",
		"parenting": "family_ask,family_reply,family_status,parenting_stage,bedtime_story,kids_food,kids_clothing,kids_activity,show_picture,show_me,find_guide,get_guide",
		"diy":       "family_ask,family_reply,family_status,find_guide,get_guide,show_me",
		"garden":    "family_ask,family_reply,family_status,plant_care,diagnose_plant,garden_jobs,show_picture,show_me,find_guide,get_guide",
		"travel":    "family_ask,family_reply,family_status,city_plan,show_place",
		"routes":    "family_ask,family_reply,family_status,transit_guide",
		"work":      "family_ask,family_reply,family_status",
		"elder":     "family_ask,family_reply,family_status",
	} {
		if got := strings.Join(ToolsFor(kind), ","); got != want {
			t.Errorf("%s: %s, want %s", kind, got, want)
		}
	}
	a := ToolsFor("cook")
	a[0] = "bash"
	if ToolsFor("cook")[0] != "family_ask" || Tools[0] != "family_ask" {
		t.Error("ToolsFor returned shared state")
	}
}

func TestApply_KnowledgeKindsGetTheirTools(t *testing.T) {
	w := newWorld(t, paneFirst)
	m := family()
	m.Avatars[0].Kind = "cook"
	m.Avatars[1].Kind = "pets"
	r0, _, err := w.run(m)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		idAda: "family_ask,family_reply,family_status,find_recipe,get_recipe,show_image,ask_choice,cook_with_me",
		idBo:  "family_ask,family_reply,family_status,pet_care,show_picture,find_guide,get_guide,show_me",
		idCy:  "family_ask,family_reply,family_status",
	}
	for id, tools := range want {
		if got := w.pane(r0.Avatars[id]).meta[domain.PaneMetaAgentTools]; got != tools {
			t.Errorf("%s: tools %q, want %q", id, got, tools)
		}
	}
	// the same manifest again writes nothing
	w.resetCounters()
	if _, _, err := w.run(m); err != nil {
		t.Fatal(err)
	}
	if w.writes() != 0 {
		t.Errorf("identical apply wrote %d times", w.writes())
	}
	// another kind's tool on a pane is replaced
	w.mu.Lock()
	w.findLocked(r0.Avatars[idAda]).meta[domain.PaneMetaAgentTools] = want[idAda] + ",pet_care"
	w.mu.Unlock()
	r, _, err := w.run(m)
	if err != nil {
		t.Fatal(err)
	}
	if !eq(r.Updated, []string{idAda}) || w.pane(r0.Avatars[idAda]).meta[domain.PaneMetaAgentTools] != want[idAda] {
		t.Errorf("widened cook pane: %+v, tools %q", r, w.pane(r0.Avatars[idAda]).meta[domain.PaneMetaAgentTools])
	}
	// a kind change changes the tools
	m.Avatars[1].Kind = "work"
	w.resetCounters()
	r, _, err = w.run(m)
	if err != nil {
		t.Fatal(err)
	}
	if !eq(r.Updated, []string{idBo}) || w.profileSets != 1 || w.pane(r0.Avatars[idBo]).meta[domain.PaneMetaAgentTools] != "family_ask,family_reply,family_status" {
		t.Errorf("kind change: %+v sets %d tools %q", r, w.profileSets, w.pane(r0.Avatars[idBo]).meta[domain.PaneMetaAgentTools])
	}
	// a cook who leaves: the retired pane is family-only again
	m.Avatars = m.Avatars[1:]
	r, _, err = w.run(m)
	if err != nil {
		t.Fatal(err)
	}
	if !eq(r.Retired, []string{idAda}) {
		t.Fatalf("retire: %+v", r)
	}
	if p := w.pane(r0.Avatars[idAda]); p.id != "" && p.meta[domain.PaneMetaAgentTools] != "family_ask,family_reply,family_status" {
		t.Errorf("retired cook pane tools %q", p.meta[domain.PaneMetaAgentTools])
	}
}

// ROUTE-P2: a routes avatar the server marks live_tools also gets the live
// stop tools; live_tools on any other kind is refused.
func TestAvatarToolsLiveRoutes(t *testing.T) {
	r := Avatar{ID: "a1", Name: "Rory", Kind: "routes", Prompt: "p"}
	if got := strings.Join(AvatarTools(r), ","); got != "family_ask,family_reply,family_status,transit_guide" {
		t.Errorf("routes without live_tools: %s", got)
	}
	r.LiveTools = true
	if got := strings.Join(AvatarTools(r), ","); got != "family_ask,family_reply,family_status,transit_guide,nearby_stops,line_stops" {
		t.Errorf("routes with live_tools: %s", got)
	}
	ok := `{"fleet":"family-0123456789ab","avatars":[{"id":"00000000-0000-4000-8000-000000000001","name":"Rory","kind":"routes","prompt":"p","live_tools":true}]}`
	m, err := Parse(strings.NewReader(ok))
	if err != nil || !m.Avatars[0].LiveTools {
		t.Fatalf("routes live_tools manifest: %v", err)
	}
	bad := strings.Replace(ok, `"kind":"routes"`, `"kind":"cook"`, 1)
	if _, err := Parse(strings.NewReader(bad)); err == nil {
		t.Error("live_tools on a cook was accepted")
	}
}

// ROUTE-P2: apply sets a live routes avatar's pane to its live allow-list,
// and back when the server stops marking it.
func TestApply_LiveRouteTools(t *testing.T) {
	w := newWorld(t, paneFirst)
	m := family()
	m.Avatars[0].Kind = "routes"
	m.Avatars[0].LiveTools = true
	r0, _, err := w.run(m)
	if err != nil {
		t.Fatal(err)
	}
	live := "family_ask,family_reply,family_status,transit_guide,nearby_stops,line_stops"
	if got := w.pane(r0.Avatars[idAda]).meta[domain.PaneMetaAgentTools]; got != live {
		t.Errorf("live routes pane tools %q, want %q", got, live)
	}
	m.Avatars[0].LiveTools = false
	r, _, err := w.run(m)
	if err != nil {
		t.Fatal(err)
	}
	if got := w.pane(r0.Avatars[idAda]).meta[domain.PaneMetaAgentTools]; !eq(r.Updated, []string{idAda}) || got != "family_ask,family_reply,family_status,transit_guide" {
		t.Errorf("live off: %+v, tools %q", r, got)
	}
}
