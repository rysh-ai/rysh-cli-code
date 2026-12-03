// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"errors"
	"fmt"

	"gopkg.in/yaml.v3"
)

// Chat search scope for agents (E7-SRCH, out/e7-srch-design.md). The section
// is optional:
//
//	search:
//	  agent_scope: session             # own_pane | session | all_sessions
//	  include_agent_transcripts: true  # false: agents search pane output and history only
//
// It binds agents (the MCP search_chats tool); a human's ##search and
// `rysh chats search` are not limited by it. Strictest wins against an org
// file, and a policy that failed to load gives agents the narrowest search
// (SearchRules), like every other rule class here.

// The agent_scope values, narrowest first.
const (
	SearchOwnPane     = "own_pane"
	SearchSession     = "session"
	SearchAllSessions = "all_sessions"
)

// searchWidth orders the scopes; the narrower one wins a merge.
var searchWidth = map[string]int{SearchOwnPane: 0, SearchSession: 1, SearchAllSessions: 2}

// SearchSpec is the search: section as written. Empty / nil means not set.
type SearchSpec struct {
	AgentScope              string `yaml:"agent_scope"`
	IncludeAgentTranscripts *bool  `yaml:"include_agent_transcripts"`
	set                     bool
}

// SearchRules is the resolved search policy for agents.
type SearchRules struct {
	AgentScope              string
	IncludeAgentTranscripts bool
	// Reason is set when the rules are the narrowest because the policy
	// failed to load.
	Reason string
}

func parseSearch(node *yaml.Node) (SearchSpec, error) {
	var spec SearchSpec
	if node == nil || node.Kind == 0 {
		return spec, nil
	}
	if node.Kind != yaml.MappingNode {
		return spec, errors.New("search: must be a mapping with agent_scope and include_agent_transcripts")
	}
	raw, err := yaml.Marshal(node)
	if err != nil {
		return spec, fmt.Errorf("search: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&spec); err != nil {
		return SearchSpec{}, fmt.Errorf("search: %w", err)
	}
	for _, k := range pairs(node) {
		if _, ok := searchWidth[spec.AgentScope]; k == "agent_scope" && !ok {
			return SearchSpec{}, fmt.Errorf("search.agent_scope must be own_pane, session or all_sessions, not %q", spec.AgentScope)
		}
	}
	spec.set = true
	return spec, nil
}

// SearchRules resolves the agents' search policy. A nil policy (none loaded
// yet) and a policy with no search: section give the defaults (session, with
// transcripts); a policy that failed to load gives own_pane without
// transcripts, with the reason.
func (p *Policy) SearchRules() SearchRules {
	r := SearchRules{AgentScope: SearchSession, IncludeAgentTranscripts: true}
	if p == nil {
		return r
	}
	if p.Err != nil {
		return SearchRules{AgentScope: SearchOwnPane, Reason: "the policy failed to load (fail-closed); fix it and run ##policy reload"}
	}
	set := false
	for _, s := range []SearchSpec{p.Search, p.OrgSearch} {
		if s.AgentScope != "" {
			if !set || searchWidth[s.AgentScope] < searchWidth[r.AgentScope] {
				r.AgentScope = s.AgentScope
			}
			set = true
		}
		if s.IncludeAgentTranscripts != nil && !*s.IncludeAgentTranscripts {
			r.IncludeAgentTranscripts = false
		}
	}
	return r
}

func (p *Policy) searchSummary() string {
	if !p.Search.set && !p.OrgSearch.set {
		return ""
	}
	r := p.SearchRules()
	return fmt.Sprintf("  search:        agent_scope=%s include_agent_transcripts=%v (agents only; humans are not limited)\n", r.AgentScope, r.IncludeAgentTranscripts)
}
