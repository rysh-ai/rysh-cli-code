// SPDX-License-Identifier: Apache-2.0

package familyserve

import "testing"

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
