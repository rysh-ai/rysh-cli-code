// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/chatsearch"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

func searchRules(scope string, transcripts bool) policy.SearchRules {
	return policy.SearchRules{AgentScope: scope, IncludeAgentTranscripts: transcripts}
}

func TestAgentSearchScopeSessionKeepsTheAgentInItsSession(t *testing.T) {
	r := searchRules(policy.SearchSession, true)
	q := chatsearch.Query{Text: "x", IncludeTranscripts: true}
	if err := agentSearchScope(r, "p1", false, "cur", &q); err != nil || !q.IncludeTranscripts || q.AllSessions {
		t.Fatalf("default query: err=%v q=%+v", err, q)
	}
	q = chatsearch.Query{Text: "x", Sessions: []string{"cur"}, PaneID: "p2"}
	if err := agentSearchScope(r, "p1", false, "cur", &q); err != nil || q.PaneID != "p2" {
		t.Fatalf("own session, another pane: err=%v q=%+v", err, q)
	}
	for name, q := range map[string]chatsearch.Query{
		"all sessions":    {Text: "x", AllSessions: true},
		"another session": {Text: "x", Sessions: []string{"other"}},
		"two sessions":    {Text: "x", Sessions: []string{"cur", "other"}},
	} {
		err := agentSearchScope(r, "p1", false, "cur", &q)
		if err == nil || !strings.Contains(err.Error(), "search.agent_scope") {
			t.Errorf("%s: err = %v, want a refusal naming search.agent_scope", name, err)
		}
	}
}

func TestAgentSearchScopeOwnPane(t *testing.T) {
	r := searchRules(policy.SearchOwnPane, true)
	q := chatsearch.Query{Text: "x"}
	if err := agentSearchScope(r, "p1", false, "cur", &q); err != nil || q.PaneID != "p1" {
		t.Fatalf("own pane by default: err=%v q=%+v", err, q)
	}
	q = chatsearch.Query{Text: "x", PaneID: "p1", Sessions: []string{"cur"}}
	if err := agentSearchScope(r, "p1", false, "cur", &q); err != nil {
		t.Fatalf("own pane named: %v", err)
	}
	for name, c := range map[string]struct {
		caller string
		q      chatsearch.Query
	}{
		"another pane":    {"p1", chatsearch.Query{Text: "x", PaneID: "p2"}},
		"all sessions":    {"p1", chatsearch.Query{Text: "x", AllSessions: true}},
		"another session": {"p1", chatsearch.Query{Text: "x", Sessions: []string{"other"}}},
		"no calling pane": {"", chatsearch.Query{Text: "x"}},
	} {
		if err := agentSearchScope(r, c.caller, false, "cur", &c.q); err == nil {
			t.Errorf("%s: accepted, q=%+v", name, c.q)
		}
	}
}

func TestAgentSearchScopeAllSessions(t *testing.T) {
	q := chatsearch.Query{Text: "x", AllSessions: true}
	if err := agentSearchScope(searchRules(policy.SearchAllSessions, true), "p1", false, "cur", &q); err != nil {
		t.Fatalf("all_sessions: %v", err)
	}
}

// SR-2: an agent driven by an outside contact gets own_pane at most,
// whatever the policy says.
func TestAgentSearchScopeContactDrivenIsOwnPaneAtMost(t *testing.T) {
	for _, scope := range []string{policy.SearchSession, policy.SearchAllSessions} {
		r := searchRules(scope, true)
		q := chatsearch.Query{Text: "x"}
		if err := agentSearchScope(r, "p1", true, "cur", &q); err != nil || q.PaneID != "p1" {
			t.Fatalf("%s: contact default: err=%v q=%+v", scope, err, q)
		}
		q = chatsearch.Query{Text: "x", PaneID: "p2"}
		if err := agentSearchScope(r, "p1", true, "cur", &q); err == nil {
			t.Fatalf("%s: a contact-driven agent read another pane", scope)
		}
		q = chatsearch.Query{Text: "x", AllSessions: true}
		if err := agentSearchScope(r, "p1", true, "cur", &q); err == nil {
			t.Fatalf("%s: a contact-driven agent searched every session", scope)
		}
	}
}

func TestAgentSearchScopeTranscriptsFollowPolicy(t *testing.T) {
	q := chatsearch.Query{Text: "x", IncludeTranscripts: true}
	if err := agentSearchScope(searchRules(policy.SearchSession, false), "p1", false, "cur", &q); err != nil || q.IncludeTranscripts {
		t.Fatalf("include_agent_transcripts false: err=%v q=%+v", err, q)
	}
}

// The --agent form of ##search runs the scope check before any source is read.
func TestSearchCommandAgentScopeRefusesBeforeReading(t *testing.T) {
	var asked []string
	var out strings.Builder
	refuse := func(q *chatsearch.Query) error {
		return agentSearchScope(searchRules(policy.SearchSession, true), "p1", false, "cur", q)
	}
	err := runScopedSearchCommand(context.Background(), &out, srchEnv(&asked), []string{"needle", "--all-sessions"}, refuse)
	if err == nil || len(asked) != 0 {
		t.Fatalf("out-of-scope agent search: err=%v asked=%v out=%q", err, asked, out.String())
	}
	out.Reset()
	if err := runScopedSearchCommand(context.Background(), &out, srchEnv(&asked), []string{"needle"}, refuse); err != nil {
		t.Fatalf("in-scope agent search: %v", err)
	}
	if strings.Join(asked, ",") != "cur" || !strings.Contains(out.String(), "needle in p2") {
		t.Fatalf("in-scope agent search: asked=%v out=%q", asked, out.String())
	}
}

func TestSearchAgentFlagIsSplitFromTheQuery(t *testing.T) {
	rest, caller, agent := splitSearchAgentFlag([]string{"--agent", "p1", "needle", "--json"})
	if !agent || caller != "p1" || strings.Join(rest, " ") != "needle --json" {
		t.Fatalf("split = %v %q %v", rest, caller, agent)
	}
	for _, args := range [][]string{{"--agent", "none", "needle"}, {"needle", "--agent"}} {
		if _, caller, agent := splitSearchAgentFlag(args); !agent || caller != "" {
			t.Fatalf("%v: caller %q agent %v, want an agent with no pane", args, caller, agent)
		}
	}
	if _, _, agent := splitSearchAgentFlag([]string{"needle"}); agent {
		t.Fatalf("a human search was marked as an agent's")
	}
}

// The ##search entry point: --agent applies the policy, and a caller pane the
// daemon cannot find gets own_pane (SR-2, fail closed).
func TestSearchCommandAgentFormIsScopedByThePolicy(t *testing.T) {
	w := &WorkspaceActor{sessionName: "cur"}
	var out strings.Builder
	err := w.handleSearchCommand(&out, []string{"--agent", "p-unknown", "needle", "--all-sessions"})
	if err == nil || !strings.Contains(err.Error(), "outside contact") {
		t.Fatalf("unknown caller pane searched every session: err=%v out=%q", err, out.String())
	}
	w.policy = &policy.Policy{Search: policy.SearchSpec{AgentScope: policy.SearchOwnPane}}
	out.Reset()
	err = w.handleSearchCommand(&out, []string{"--agent", "none", "needle"})
	if err == nil || !strings.Contains(err.Error(), "search.agent_scope is own_pane") {
		t.Fatalf("own_pane with no caller pane: err=%v out=%q", err, out.String())
	}
}

// An in-daemon agent's rysh_command ##search reaches the scoped form: the
// rewritten line is refused out of scope, and the agent cannot name another
// caller pane.
func TestAgentRyshCommandSearchIsRefusedOutOfScope(t *testing.T) {
	w := &WorkspaceActor{sessionName: "cur",
		policy: &policy.Policy{Search: policy.SearchSpec{AgentScope: policy.SearchSession}}}
	for _, body := range []string{"search needle --all-sessions", "search --agent none needle --session other"} {
		fields := strings.Fields(tools.ScopeAgentSearchCommand(body, "p-agent"))
		var out strings.Builder
		if err := w.handleSearchCommand(&out, fields[1:]); err == nil {
			t.Fatalf("%q ran: %q", body, out.String())
		}
	}
}

// SR-2b: a search marked --contact (a humanoid's rysh_command) is own pane at
// most even with no caller pane, where the policy alone would allow the session.
func TestContactSearchIsOwnPaneAtMostWithoutAPane(t *testing.T) {
	w := &WorkspaceActor{sessionName: "cur",
		policy: &policy.Policy{Search: policy.SearchSpec{AgentScope: policy.SearchSession}}}
	for _, body := range []string{"search needle", "search needle --session cur", "search needle --contact"} {
		fields := strings.Fields(tools.ScopeContactSearchCommand(body, ""))
		var out strings.Builder
		err := w.handleSearchCommand(&out, fields[1:])
		if err == nil || !strings.Contains(err.Error(), "outside contact") {
			t.Fatalf("%q from a contact agent with no pane: err=%v out=%q", body, err, out.String())
		}
	}
	// a human ##search that types --contact is not made an agent's search
	if rest, scope := w.searchCommandScope([]string{"needle", "--contact"}); scope != nil || strings.Join(rest, " ") != "needle" {
		t.Fatalf("human --contact: rest %v scoped %v", rest, scope != nil)
	}
}

// RT-1 (security-lead ledger 573): read_transcript follows the search policy.
// session and all_sessions read any pane here; own_pane, transcripts off, a
// contact-driven or unknown caller and a policy that failed to load read the
// caller's own pane only; no caller pane under own_pane reads nothing.
func TestAgentTranscriptScope(t *testing.T) {
	failed := (&policy.Policy{Err: errors.New("bad yaml")}).SearchRules()
	cases := []struct {
		name    string
		r       policy.SearchRules
		caller  string
		contact bool
		target  string
		ok      bool
	}{
		{"session other", searchRules(policy.SearchSession, true), "p1", false, "p2", true},
		{"all_sessions other", searchRules(policy.SearchAllSessions, true), "p1", false, "p2", true},
		{"own_pane own", searchRules(policy.SearchOwnPane, true), "p1", false, "p1", true},
		{"own_pane other", searchRules(policy.SearchOwnPane, true), "p1", false, "p2", false},
		{"own_pane no caller", searchRules(policy.SearchOwnPane, true), "", false, "p2", false},
		{"transcripts off other", searchRules(policy.SearchSession, false), "p1", false, "p2", false},
		{"transcripts off own", searchRules(policy.SearchSession, false), "p1", false, "p1", true},
		{"contact other", searchRules(policy.SearchAllSessions, true), "p1", true, "p2", false},
		{"contact own", searchRules(policy.SearchAllSessions, true), "p1", true, "p1", true},
		{"policy failed other", failed, "p1", false, "p2", false},
		{"no target", searchRules(policy.SearchSession, true), "p1", false, "", false},
	}
	for _, c := range cases {
		err := agentTranscriptScope(c.r, c.caller, c.contact, c.target)
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v, want ok=%v", c.name, err, c.ok)
		}
	}
}

// The ##search --transcript-of form is the daemon side of that check: an
// unknown caller pane is contact-driven (own pane only), and a policy that
// failed to load refuses another pane.
func TestSearchCommandTranscriptOfIsScoped(t *testing.T) {
	w := &WorkspaceActor{sessionName: "cur"}
	var out strings.Builder
	if err := w.handleSearchCommand(&out, []string{"--agent", "p-unknown", "--transcript-of", "p2"}); err == nil {
		t.Fatalf("unknown caller read another pane's transcript: %q", out.String())
	}
	w.policy = &policy.Policy{Err: errors.New("bad yaml")}
	out.Reset()
	if err := w.handleSearchCommand(&out, []string{"--agent", "none", "--transcript-of", "p2"}); err == nil {
		t.Fatalf("failed policy, no caller: read a transcript: %q", out.String())
	}
	w.policy = &policy.Policy{Search: policy.SearchSpec{AgentScope: policy.SearchOwnPane}}
	out.Reset()
	if err := w.handleSearchCommand(&out, []string{"--agent", "none", "--transcript-of", "p2", "extra"}); err == nil {
		t.Fatalf("extra words after --transcript-of were accepted: %q", out.String())
	}
	w.policy = nil // defaults: session, transcripts on
	out.Reset()
	if err := w.handleSearchCommand(&out, []string{"--agent", "none", "--transcript-of", "p2"}); err != nil || !strings.Contains(out.String(), `"ok":true`) {
		t.Fatalf("session scope: err=%v out=%q", err, out.String())
	}
	// SR-2b: the --contact mark a contact's rysh_command adds narrows the
	// transcript check too, with or without a caller pane.
	for _, args := range [][]string{
		{"--agent", "none", "--contact", "--transcript-of", "p2"},
		{"--contact", "--transcript-of", "p2"},
	} {
		out.Reset()
		if err := w.handleSearchCommand(&out, args); err == nil || !strings.Contains(err.Error(), "outside contact") {
			t.Fatalf("%v: a contact read another pane's transcript: err=%v out=%q", args, err, out.String())
		}
	}
}
