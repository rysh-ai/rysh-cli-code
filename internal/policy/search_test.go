// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"strings"
	"testing"
)

func TestSearchDefaultsWithNoPolicyFile(t *testing.T) {
	r := Load(t.TempDir()).SearchRules()
	if r.AgentScope != SearchSession || !r.IncludeAgentTranscripts || r.Reason != "" {
		t.Fatalf("defaults = %+v", r)
	}
	var nilPolicy *Policy
	if r := nilPolicy.SearchRules(); r.AgentScope != SearchSession || !r.IncludeAgentTranscripts {
		t.Fatalf("nil policy (no policy loaded yet) = %+v, want the defaults", r)
	}
}

func TestSearchSectionParses(t *testing.T) {
	p := Load(writeMemoryPolicy(t, "search:\n  agent_scope: own_pane\n  include_agent_transcripts: false\n"))
	if p.Err != nil {
		t.Fatalf("Err = %v", p.Err)
	}
	r := p.SearchRules()
	if r.AgentScope != SearchOwnPane || r.IncludeAgentTranscripts {
		t.Fatalf("rules = %+v", r)
	}
	if !strings.Contains(p.Summary(), "search:") || !strings.Contains(p.Summary(), "own_pane") {
		t.Fatalf("##policy summary does not show the search section:\n%s", p.Summary())
	}
	if r := Load(writeMemoryPolicy(t, "search:\n  agent_scope: all_sessions\n")).SearchRules(); r.AgentScope != SearchAllSessions || !r.IncludeAgentTranscripts {
		t.Fatalf("all_sessions = %+v", r)
	}
}

func TestSearchSectionFailsClosed(t *testing.T) {
	for name, doc := range map[string]string{
		"unknown scope":     "search:\n  agent_scope: everything\n",
		"empty scope":       "search:\n  agent_scope: \"\"\n",
		"unknown key":       "search:\n  agent_scope: session\n  humans: own_pane\n",
		"not a map":         "search: own_pane\n",
		"transcripts value": "search:\n  include_agent_transcripts: sometimes\n",
	} {
		p := Load(writeMemoryPolicy(t, doc))
		if p.Err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		r := p.SearchRules()
		if r.AgentScope != SearchOwnPane || r.IncludeAgentTranscripts || r.Reason == "" {
			t.Errorf("%s: a broken policy must give agents the narrowest search with a reason, got %+v", name, r)
		}
	}
}

func TestSearchStrictestWinsAgainstTheOrgFile(t *testing.T) {
	load := func(doc string) *Policy {
		if doc == "" {
			return Load(t.TempDir())
		}
		return Load(writeMemoryPolicy(t, doc))
	}
	for _, c := range []struct {
		name, org, proj string
		scope           string
		transcripts     bool
	}{
		{"org narrows", "search:\n  agent_scope: own_pane\n", "search:\n  agent_scope: all_sessions\n", SearchOwnPane, true},
		{"project narrows", "search:\n  agent_scope: all_sessions\n", "search:\n  agent_scope: session\n", SearchSession, true},
		{"org alone", "search:\n  agent_scope: all_sessions\n", "", SearchAllSessions, true},
		{"project drops transcripts", "", "search:\n  include_agent_transcripts: false\n", SearchSession, false},
		{"org drops transcripts", "search:\n  include_agent_transcripts: false\n", "search:\n  include_agent_transcripts: true\n", SearchSession, false},
	} {
		r := Merge(load(c.org), load(c.proj)).SearchRules()
		if r.AgentScope != c.scope || r.IncludeAgentTranscripts != c.transcripts {
			t.Errorf("%s: %+v, want scope %s transcripts %v", c.name, r, c.scope, c.transcripts)
		}
	}
}
