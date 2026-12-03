// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/chatsearch"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

// SR-5 (security-lead ledger 516): a #### command relayed from a control-share
// controller, a mirror tab or remote-serve (MsgExecRyshOnPane) runs as an
// outside party, not as the owner: its target pane only, so never another
// session, another pane or the shell history, whatever the policy says and
// whatever --agent it carries.
func TestRelayedSearchIsRefusedOutsideItsTargetPane(t *testing.T) {
	w := &WorkspaceActor{sessionName: "cur",
		policy: &policy.Policy{Search: policy.SearchSpec{AgentScope: policy.SearchAllSessions}}}
	for _, args := range [][]string{
		{"needle", "--all-sessions"},
		{"needle", "--session", "other"},
		{"needle", "--pane", "p-other"},
		{"--agent", "none", "needle", "--all-sessions"},
		{"--agent", "p-other", "needle", "--pane", "p-other"},
	} {
		var out strings.Builder
		var err error
		w.withRelayedRysh("p-target", func() { err = w.handleSearchCommand(&out, args) })
		if err == nil {
			t.Errorf("relayed ##search %q ran: %q", args, out.String())
		}
	}
	if w.relayedRysh || w.relayedRyshPane != "" {
		t.Fatal("relay marker left set after the command")
	}
}

func TestRelayedSearchIsPinnedToItsTargetPane(t *testing.T) {
	w := &WorkspaceActor{sessionName: "cur",
		policy: &policy.Policy{Search: policy.SearchSpec{AgentScope: policy.SearchAllSessions}}}
	var scope func(*chatsearch.Query) error
	w.withRelayedRysh("p-target", func() { _, scope = w.searchCommandScope([]string{"--agent", "p-other", "needle"}) })
	if scope == nil {
		t.Fatal("relayed ##search has no scope check")
	}
	q := chatsearch.Query{Text: "needle", IncludeTranscripts: true}
	if err := scope(&q); err != nil {
		t.Fatal(err)
	}
	// A pane-scoped query never reads the shell history (chatsearch scanner).
	if q.PaneID != "p-target" || q.AllSessions || len(q.Sessions) != 0 {
		t.Fatalf("relayed query not pinned to its target pane: %+v", q)
	}

	var none func(*chatsearch.Query) error
	w.withRelayedRysh("", func() { _, none = w.searchCommandScope([]string{"needle"}) })
	if err := none(&chatsearch.Query{Text: "needle"}); err == nil {
		t.Fatal("relayed ##search with no target pane ran")
	}
}

// The owner's own ##search stays unscoped outside a relay.
func TestOwnerSearchIsNotScopedOutsideARelay(t *testing.T) {
	w := &WorkspaceActor{sessionName: "cur"}
	if _, scope := w.searchCommandScope([]string{"needle", "--all-sessions"}); scope != nil {
		t.Fatal("owner ##search got a scope check")
	}
}

// SR-2d: the dispatcher and rysh_command's rewrite agree on which words are
// ##search. The dispatcher looks the word up exactly (no case folding, no
// alias), so "Search" and "##search" are not search for either of them.
func TestSearchWordMatchesTheDispatcherExactly(t *testing.T) {
	spec, ok := lookupRyshCommand("search")
	if !ok || spec.name != "search" {
		t.Fatal("search is not in the dispatch table")
	}
	for word, c := range ryshCommandIndex {
		if c == spec && word != "search" {
			t.Errorf("dispatcher reaches search by %q; rysh_command only rewrites \"search\"", word)
		}
	}
	for _, word := range []string{"Search", "SEARCH", "##search", "#search", "search\u200b"} {
		if _, ok := lookupRyshCommand(word); ok {
			t.Errorf("dispatcher resolves %q", word)
		}
		body := word + " needle --all-sessions"
		if got := tools.ScopeAgentSearchCommand(body, "p1"); got != body {
			t.Errorf("rysh_command rewrote %q to %q", body, got)
		}
	}
	if got := tools.ScopeAgentSearchCommand("search needle", "p1"); got != "search --agent p1 needle" {
		t.Errorf("rysh_command did not scope search: %q", got)
	}
}
