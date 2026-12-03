// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/llms"
)

// C5-REMOTE W3: the snapshot names the session's models (names only, no key,
// no API id) and each pane's effective model, so the phone can show and pick
// it. The pane resolves as the daemon runs it: its own ##pane model, else the
// nearest bound scope, else the session's ##llm; a mirror tab's panes are the
// source's and carry none.
func TestSnapshotCarriesTheModelsAndEachPanesModel(t *testing.T) {
	dir := t.TempDir()
	store := llms.NewStore(dir)
	for _, s := range []llms.ModelSpec{
		{Provider: "anthropic", Name: "opus", Model: "claude-opus-x"},
		{Provider: "anthropic", Name: "sonnet", Model: "claude-sonnet-x"},
		{Provider: "openai", Name: "gpt-x", Model: "gpt-x-1", Disabled: true},
		// Same API id under another provider: the pane's anthropic override is
		// still the anthropic entry.
		{Provider: "ollama", Name: "opus-proxy", Model: "claude-opus-x"},
	} {
		if _, err := store.Add(s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.SetDisabled("openai", "gpt-x", true); err != nil {
		t.Fatal(err)
	}
	w := &WorkspaceActor{cfg: config.Config{RyshDir: dir}, workspaceName: "main", sessionLLMRef: "anthropic/sonnet"}
	w.setModelBinding(scopeLane, "lane-b", modelBinding{Ref: "anthropic/opus", Provider: "anthropic", Model: "claude-opus-x"})
	pane := func(id string) domain.PaneSnapshot { return domain.PaneSnapshot{ID: id, ProviderName: "anthropic"} }
	own := pane("p-own")
	own.ProviderOverride, own.ProviderOverrideModel = "anthropic", "claude-opus-x"
	snap := domain.WorkspaceSnapshot{Tabs: []domain.TabSnapshot{
		{ID: "tab-1", Lanes: []domain.LaneSnapshot{
			{ID: "lane-a", PaneGroups: []domain.PaneGroupSnapshot{{ID: "g1", Panes: []domain.PaneSnapshot{pane("p-session"), own}}}},
			{ID: "lane-b", PaneGroups: []domain.PaneGroupSnapshot{{ID: "g2", Panes: []domain.PaneSnapshot{pane("p-lane")}}}},
		}},
		{ID: mirrorTabID("share1"), Lanes: []domain.LaneSnapshot{
			{ID: "lane-m", PaneGroups: []domain.PaneGroupSnapshot{{ID: "gm", Panes: []domain.PaneSnapshot{pane("p-mirror")}}}},
		}},
	}}
	w.snapshotModels(&snap)

	var got []string
	for _, m := range snap.LLMModels {
		got = append(got, m.Provider+"/"+m.Name+map[bool]string{true: " disabled"}[m.Disabled])
	}
	if strings.Join(got, ",") != "anthropic/opus,anthropic/sonnet,ollama/opus-proxy,openai/gpt-x disabled" {
		t.Errorf("llm_models = %v", got)
	}
	want := map[string][2]string{
		"p-session": {"sonnet", "anthropic/sonnet"},
		"p-own":     {"opus", "anthropic/opus"},
		"p-lane":    {"opus", "anthropic/opus"},
		"p-mirror":  {"", ""},
	}
	for _, tab := range snap.Tabs {
		for _, l := range tab.Lanes {
			for _, g := range l.PaneGroups {
				for _, p := range g.Panes {
					if w := want[p.ID]; p.Model != w[0] || p.ModelRef != w[1] {
						t.Errorf("%s: model %q ref %q, want %q %q", p.ID, p.Model, p.ModelRef, w[0], w[1])
					}
				}
			}
		}
	}
	b, _ := json.Marshal(snap)
	for _, leak := range []string{"claude-sonnet-x", "gpt-x-1"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("the snapshot JSON carries the API id %q; names only", leak)
		}
	}
	if !strings.Contains(string(b), `"llm_models":[{"provider":"anthropic","name":"opus"}`) || !strings.Contains(string(b), `"model_ref":"anthropic/opus"`) {
		t.Errorf("json names: %s", b)
	}
}
