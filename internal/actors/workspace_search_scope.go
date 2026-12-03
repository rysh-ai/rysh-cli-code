// SPDX-License-Identifier: Apache-2.0

package actors

// workspace_search_scope.go — E7-SRCH, the agent half of ##search: the
// search: policy block applied to an agent's query (the MCP search_chats tool
// sends `##search --agent <pane|none> …`). A human's ##search is not limited.
// An out-of-scope argument is refused, never narrowed silently.

import (
	"context"
	"fmt"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/chatsearch"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// searchAgentNone is the --agent value for a caller that runs in no pane.
const searchAgentNone = "none"

// splitSearchAgentFlag takes `--agent <pane|none>` out of ##search's
// arguments. agent reports the flag was there; caller is the calling pane,
// "" for none (or a missing value: the narrowest reading).
func splitSearchAgentFlag(args []string) (rest []string, caller string, agent bool) {
	rest = make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] != "--agent" {
			rest = append(rest, args[i])
			continue
		}
		agent = true
		if i+1 < len(args) {
			i++
			if v := args[i]; v != searchAgentNone {
				caller = v
			}
		}
	}
	return rest, caller, agent
}

// agentSearchScope checks an agent's query against r and fills in what the
// scope implies. caller is the agent's pane ("" when it runs in none);
// contact marks an agent driven by an outside contact, which gets own_pane at
// most whatever r says (SR-2). cur is this daemon's session.
func agentSearchScope(r policy.SearchRules, caller string, contact bool, cur string, q *chatsearch.Query) error {
	scope := r.AgentScope
	if contact {
		scope = policy.SearchOwnPane
	}
	why := "search.agent_scope is " + scope
	if contact {
		why = "an agent driven by an outside contact searches its own pane only"
	} else if r.Reason != "" {
		why += " (" + r.Reason + ")"
	}
	otherSession := q.AllSessions
	for _, s := range q.Sessions {
		if strings.TrimSpace(s) != cur {
			otherSession = true
		}
	}
	switch scope {
	case policy.SearchAllSessions:
	case policy.SearchSession:
		if otherSession {
			return fmt.Errorf("%s: an agent searches this session only", why)
		}
	default: // own_pane, and anything unknown
		if caller == "" {
			return fmt.Errorf("%s: this agent runs in no pane, so it has nothing to search", why)
		}
		if otherSession || (q.PaneID != "" && q.PaneID != caller) {
			return fmt.Errorf("%s: an agent searches its own pane only", why)
		}
		q.PaneID = caller
	}
	q.IncludeTranscripts = q.IncludeTranscripts && r.IncludeAgentTranscripts
	return nil
}

// splitSearchContactFlag takes "--contact" out of ##search's arguments: the
// mark a contact-driven agent's rysh_command puts on its search (SR-2b). It
// only narrows, so whoever writes it gets no more than without it.
func splitSearchContactFlag(args []string) (rest []string, contact bool) {
	rest = make([]string, 0, len(args))
	for _, a := range args {
		if a == "--contact" {
			contact = true
			continue
		}
		rest = append(rest, a)
	}
	return rest, contact
}

// agentSearchScoper is the scope check for one ##search --agent call, built
// on the actor goroutine (the policy and the caller's pane are actor state).
// marked is the --contact mark (SR-2b): a contact's agent, whatever its pane.
func (w *WorkspaceActor) agentSearchScoper(caller string, marked bool) func(*chatsearch.Query) error {
	contact := marked
	if caller != "" && !contact {
		// Any tab, not just the active one. A caller pane this daemon cannot
		// find is treated as contact-driven: the narrowest reading.
		p := w.paneSnapshotByID(caller)
		contact = p == nil || p.RegisteredHumanoid != ""
	}
	return w.searchScoper(caller, contact)
}

func (w *WorkspaceActor) searchScoper(caller string, contact bool) func(*chatsearch.Query) error {
	rules := w.policy.SearchRules()
	cur := strings.TrimSpace(w.sessionName)
	if cur == "" {
		cur = "default"
	}
	return func(q *chatsearch.Query) error { return agentSearchScope(rules, caller, contact, cur, q) }
}

// withRelayedRysh runs one #### command relayed from outside this daemon (a
// control-share controller, a mirror tab, remote-serve: MsgExecRyshOnPane)
// with the relay marker set. Like inputTyped it is actor state set and cleared
// around one synchronous dispatch.
func (w *WorkspaceActor) withRelayedRysh(paneID string, run func()) {
	w.relayedRysh, w.relayedRyshPane = true, paneID
	defer func() { w.relayedRysh, w.relayedRyshPane = false, "" }()
	run()
}

// searchCommandScope splits ##search's arguments and picks its scope check:
// a relayed command runs as an outside party on its target pane, whatever
// --agent it carries (SR-5); the --agent form is scoped by the search: policy;
// the owner's own ##search is not limited (nil).
func (w *WorkspaceActor) searchCommandScope(args []string) ([]string, func(*chatsearch.Query) error) {
	rest, caller, agent := splitSearchAgentFlag(args)
	rest, marked := splitSearchContactFlag(rest)
	switch {
	case w.relayedRysh:
		return rest, w.searchScoper(w.relayedRyshPane, true)
	case agent:
		return rest, w.agentSearchScoper(caller, marked)
	}
	return rest, nil
}

// agentTranscriptScope is the search policy applied to an agent reading
// target's transcript (MCP read_transcript, security-lead ledger 573 RT-1).
// session and all_sessions read any pane here. own_pane, transcripts off, a
// contact-driven caller and a policy that failed to load (own_pane without
// transcripts) read the caller's own pane only; with no caller pane, nothing.
func agentTranscriptScope(r policy.SearchRules, caller string, contact bool, target string) error {
	if target == "" {
		return fmt.Errorf("--transcript-of needs a pane id")
	}
	scope := r.AgentScope
	why := "search.agent_scope is " + scope
	switch {
	case contact:
		scope, why = policy.SearchOwnPane, "an agent driven by an outside contact"
	case !r.IncludeAgentTranscripts:
		scope, why = policy.SearchOwnPane, "search.include_agent_transcripts is false"
	}
	if r.Reason != "" && !contact {
		why += " (" + r.Reason + ")"
	}
	switch scope {
	case policy.SearchSession, policy.SearchAllSessions:
		return nil
	}
	if caller == "" {
		return fmt.Errorf("%s: this agent runs in no pane, so it reads no transcript", why)
	}
	if target != caller {
		return fmt.Errorf("%s: an agent reads its own pane's transcript only", why)
	}
	return nil
}

// takeTranscriptOf takes `--transcript-of <pane>` out of ##search's
// arguments: the check-only form read_transcript asks before it reads.
func takeTranscriptOf(args []string) (rest []string, target string, ok bool) {
	for i, a := range args {
		if a != "--transcript-of" {
			continue
		}
		rest = append(append([]string{}, args[:i]...), args[i+1:]...)
		if i+1 < len(args) {
			target = args[i+1]
			rest = append(append([]string{}, args[:i]...), args[i+2:]...)
		}
		return rest, target, true
	}
	return args, "", false
}

// checkTranscriptScope answers `##search --agent <pane|none> [--contact]
// --transcript-of <pane>`: {"ok":true}, or the refusal. A relayed command is
// an outside party (SR-5), so is a --contact mark (SR-2b); a caller pane this
// daemon cannot find is contact-driven.
func (w *WorkspaceActor) checkTranscriptScope(out *strings.Builder, args []string, target string) error {
	rest, caller, agent := splitSearchAgentFlag(args)
	rest, contact := splitSearchContactFlag(rest)
	if len(rest) > 0 {
		return fmt.Errorf("usage: ##search --agent <pane|none> --transcript-of <pane>")
	}
	switch {
	case w.relayedRysh:
		caller, contact = w.relayedRyshPane, true
	case agent && caller != "" && !contact:
		p := w.paneSnapshotByID(caller)
		contact = p == nil || p.RegisteredHumanoid != ""
	}
	if err := agentTranscriptScope(w.policy.SearchRules(), caller, contact, target); err != nil {
		return err
	}
	out.WriteString("{\"ok\":true}\n")
	return nil
}

// handleSearchCommand implements ##search over this daemon's sources.
func (w *WorkspaceActor) handleSearchCommand(out *strings.Builder, args []string) error {
	if rest, target, ok := takeTranscriptOf(args); ok {
		return w.checkTranscriptScope(out, rest, target)
	}
	rest, scope := w.searchCommandScope(args)
	return runScopedSearchCommand(context.Background(), out, w.chatSearchEnv(), rest, scope)
}
