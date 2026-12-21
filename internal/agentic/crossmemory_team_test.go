// SPDX-License-Identifier: Apache-2.0

package agentic

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/memory"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// TEAM-MEM cli half: the team entries the WorkspaceActor hands down are
// injected after the local block, inside the random fence (session-persist
// N-3), and the prompt stays byte-equal while nothing changes, so a rebuild
// does not re-broadcast every pane's prompt.

func teamSetup(t *testing.T, team *[]memory.TeamEntry) *Setup {
	t.Helper()
	s, store := memorySetup(t)
	if _, err := store.Add(memory.KindFact, "local fact one", memory.SourceUser, nil); err != nil {
		t.Fatal(err)
	}
	s.TeamMemory = func() []memory.TeamEntry { return *team }
	s.RebuildMemory()
	return s
}

func TestTeamMemoryInjectedAfterLocalInsideTheFence(t *testing.T) {
	team := []memory.TeamEntry{{ID: "t1", Kind: memory.KindNote, Text: "team says use tabs", Author: "p***@example.com", AuthorID: "u1"}}
	s := teamSetup(t, &team)
	p := s.SystemPrompt
	li, ti, fi := strings.Index(p, "local fact one"), strings.Index(p, "team says use tabs"), strings.Index(p, "<team-notes fence=")
	if li < 0 || ti < 0 || fi < 0 {
		t.Fatalf("prompt lacks the local entry, the team entry or the fence:\n%s", p)
	}
	if !(li < fi && fi < ti) {
		t.Fatalf("want local, then fence, then team entry:\n%s", p)
	}
}

func TestTeamBlockStableWhileNothingChanges(t *testing.T) {
	team := []memory.TeamEntry{{ID: "t1", Kind: memory.KindNote, Text: "team says use tabs", Author: "p***@example.com", AuthorID: "u1"}}
	s := teamSetup(t, &team)
	first := s.SystemPrompt
	s.RebuildMemory()
	if s.SystemPrompt != first {
		t.Fatal("a rebuild with the same entries changed the prompt (the fence must be reused until something changes)")
	}
	team = append(team, memory.TeamEntry{ID: "t2", Kind: memory.KindFact, Text: "ci on mac", Author: "q***@example.com", AuthorID: "u2"})
	s.RebuildMemory()
	if s.SystemPrompt == first || !strings.Contains(s.SystemPrompt, "ci on mac") {
		t.Fatal("a new team entry did not reach the prompt")
	}
	if fenceOf(first) == fenceOf(s.SystemPrompt) {
		t.Fatal("changed team entries kept the old fence")
	}
}

func fenceOf(p string) string {
	i := strings.Index(p, `<team-notes fence="`)
	if i < 0 {
		return ""
	}
	return p[i : i+len(`<team-notes fence="`)+32]
}

func TestNoTeamBlockWhenInjectionOff(t *testing.T) {
	team := []memory.TeamEntry{{ID: "t1", Kind: memory.KindNote, Text: "team says use tabs", Author: "p***@example.com", AuthorID: "u1"}}
	s := teamSetup(t, &team)
	no := false
	p := policy.Empty()
	p.Memory.Inject = &no
	s.SetMemoryRules(p.MemoryRules())
	if strings.Contains(s.SystemPrompt, "team says use tabs") || strings.Contains(s.SystemPrompt, "team-notes") {
		t.Fatalf("inject: false still injected team memory:\n%s", s.SystemPrompt)
	}
}
