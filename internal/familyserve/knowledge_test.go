// SPDX-License-Identifier: Apache-2.0

package familyserve

import (
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// Hosted avatars with heymates knowledge tools (rysh-shared knowledge): serve
// drives a pane whose allow-list is the family tools plus knowledge tools,
// and the parts show_image adds during a turn ride that turn's done line
// (`parts`, absent when there are none). Parts outside the turn's own run,
// or not exactly as show_image builds them, never ride it.

func TestFamilyOnly_KnowledgeToolsAllowed(t *testing.T) {
	for tools, want := range map[string]bool{
		familyTools + ",find_recipe,get_recipe,show_image": true,
		familyTools + ",pet_care":                          true,
		familyTools + ",suggest_titles,trends":             true,
		"family_reply,kids_food":                           true,
		familyTools + ",find_recipe,bash":                  false,
		"show_image,web_search":                            false,
		"find_recipe,file_write":                           false,
	} {
		if got := FamilyOnly(map[string]string{"agent.tools": tools}); got != want {
			t.Errorf("%q: FamilyOnly %v, want %v", tools, got, want)
		}
	}
}

// ROUTE-P2: the live stop tools are family-only tools too (they only call
// the server's family gateway).
func TestFamilyOnly_LiveRouteToolsAllowed(t *testing.T) {
	for tools, want := range map[string]bool{
		familyTools + ",transit_guide,nearby_stops,line_stops": true,
		familyTools + ",nearby_stops,bash":                     false,
	} {
		if got := FamilyOnly(map[string]string{"agent.tools": tools}); got != want {
			t.Errorf("%q: FamilyOnly %v, want %v", tools, got, want)
		}
	}
}

// MEM-HOSTED: a hosted mate with memory holds remember, which only calls the
// family gateway; serve still drives its pane.
func TestFamilyOnly_RememberAllowed(t *testing.T) {
	meta := map[string]string{domain.PaneMetaAgentTools: "family_ask,family_reply,family_status,remember"}
	if !FamilyOnly(meta) {
		t.Error("a family pane with remember is refused")
	}
}
