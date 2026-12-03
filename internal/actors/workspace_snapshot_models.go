// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"time"

	sharedprovider "github.com/rysh-ai/rysh-cli-shared/provider"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/llms"
)

// llmRegistryTTL bounds how often a snapshot re-reads .rysh/llms: snapshots
// tick often, model edits are rare, and ##llm changes show within it.
const llmRegistryTTL = 5 * time.Second

// snapshotModels fills C5-REMOTE W3: the registry by name (llm_models) and
// each pane's effective model (model, model_ref), resolved as the daemon runs
// it: the pane's own ##pane model, else the nearest bound scope, else the
// session's ##llm, else the config default. A mirror tab's panes belong to the
// source session and get none.
func (w *WorkspaceActor) snapshotModels(snap *domain.WorkspaceSnapshot) {
	reg := w.llmRegistryList()
	for _, m := range reg {
		snap.LLMModels = append(snap.LLMModels, domain.LLMModelEntry{Provider: m.Provider, Name: m.Name, Disabled: m.Disabled})
	}
	for ti := range snap.Tabs {
		tab := &snap.Tabs[ti]
		if isMirrorTabID(tab.ID) {
			continue
		}
		for li := range tab.Lanes {
			lane := &tab.Lanes[li]
			for gi := range lane.PaneGroups {
				g := &lane.PaneGroups[gi]
				for pi := range g.Panes {
					p := &g.Panes[pi]
					p.Model, p.ModelRef = w.paneEffectiveModel(reg, p, paneCoords{TabID: tab.ID, LaneID: lane.ID, GroupID: g.ID, PaneID: p.ID})
				}
			}
		}
	}
}

// paneEffectiveModel returns the pane's model name and registry ref, or the
// API id and no ref when no single registry entry is it.
func (w *WorkspaceActor) paneEffectiveModel(reg []llms.ModelSpec, p *domain.PaneSnapshot, c paneCoords) (string, string) {
	if p.ProviderOverrideModel != "" {
		return modelByAPIID(reg, p.ProviderOverride, p.ProviderOverrideModel)
	}
	if b, _ := w.resolveInheritedModel(c); !b.Empty() {
		if prov, name, err := llms.ParseRef(b.Ref); err == nil {
			return name, prov + "/" + name
		}
		return modelByAPIID(reg, b.Provider, b.Model)
	}
	if prov, name, err := llms.ParseRef(w.sessionLLMRef); err == nil {
		return name, prov + "/" + name
	}
	def := w.cfg.DefaultModel
	if def == "" {
		def = sharedprovider.DefaultClaudeModel
	}
	return modelByAPIID(reg, "anthropic", def)
}

// modelByAPIID maps a provider family + API id back to its registry entry
// when exactly one matches.
func modelByAPIID(reg []llms.ModelSpec, provider, apiID string) (string, string) {
	var hit *llms.ModelSpec
	for i := range reg {
		if reg[i].Model == apiID && providerFamily(reg[i].Provider) == providerFamily(provider) {
			if hit != nil {
				return apiID, ""
			}
			hit = &reg[i]
		}
	}
	if hit == nil {
		return apiID, ""
	}
	return hit.Name, hit.Provider + "/" + hit.Name
}

// llmRegistryList is the registry in ##llm list order, cached for
// llmRegistryTTL; an unreadable registry lists nothing.
func (w *WorkspaceActor) llmRegistryList() []llms.ModelSpec {
	if !w.llmRegistryAt.IsZero() && time.Since(w.llmRegistryAt) < llmRegistryTTL {
		return w.llmRegistry
	}
	w.llmRegistry, w.llmRegistryAt = nil, time.Now()
	if w.cfg.RyshDir == "" {
		return nil
	}
	providers, byProvider, err := llms.NewStore(w.cfg.RyshDir).List()
	if err != nil {
		return nil
	}
	for _, prov := range providers {
		for _, m := range byProvider[prov] {
			m.Provider = prov
			w.llmRegistry = append(w.llmRegistry, m)
		}
	}
	return w.llmRegistry
}
