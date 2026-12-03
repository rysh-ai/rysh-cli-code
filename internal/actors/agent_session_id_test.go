// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
)

// SP-1 (security-lead ledger 319): a session id reaches a shell command line
// ("claude --resume <id>", "codex resume <id>"), and ##rysh restore <file> can
// set it from a file. Only a canonical uuid may ever be put there.

const goodSID = "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"

var badSIDs = []string{
	"abc",
	"{" + goodSID + "}",
	"urn:uuid:" + goodSID,
	goodSID + "; touch /tmp/sp1-pwned",
	goodSID + " --dangerously-skip-permissions",
	"$(touch /tmp/sp1-pwned)",
	"x`id`",
}

func TestValidAgentSessionID(t *testing.T) {
	for _, ok := range []string{goodSID, strings.ToUpper(goodSID)} {
		if !validAgentSessionID(ok) {
			t.Errorf("%q must be valid", ok)
		}
	}
	for _, bad := range append(badSIDs, "", goodSID+"\n", " "+goodSID) {
		if validAgentSessionID(bad) {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestNativeAgentCommandRefusesABadSessionID(t *testing.T) {
	for _, bad := range badSIDs {
		for _, spec := range []nativeAgentSpec{
			{Kind: nativeAgentClaude, SessionID: bad, Resume: true},
			{Kind: nativeAgentClaude, SessionID: bad},
			{Kind: nativeAgentCodex, SessionID: bad, Resume: true},
		} {
			cmd := nativeAgentCommand(spec)
			if strings.Contains(cmd, "sp1-pwned") || strings.Contains(cmd, "id`") || strings.Contains(cmd, "skip-permissions") || strings.Contains(cmd, "abc") {
				t.Errorf("%s resume=%v sid %q reached the command line:\n%s", spec.Kind, spec.Resume, bad, cmd)
			}
			if !strings.Contains(cmd, agentSessionIDRefusal) {
				t.Errorf("%s resume=%v sid %q: no refusal line:\n%s", spec.Kind, spec.Resume, bad, cmd)
			}
			if strings.Contains(cmd, "claude --") || strings.Contains(cmd, "codex resume") {
				t.Errorf("%s resume=%v sid %q still launches the agent:\n%s", spec.Kind, spec.Resume, bad, cmd)
			}
		}
	}
	if cmd := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: goodSID, Resume: true}); !strings.Contains(cmd, "claude --resume "+goodSID) {
		t.Errorf("a valid id must still resume:\n%s", cmd)
	}
	if cmd := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentCodex, Resume: true}); !strings.Contains(cmd, "codex resume --last") {
		t.Errorf("codex with no id keeps its --last fallback:\n%s", cmd)
	}
}

func TestAnsaResumeCommandRefusesABadSessionID(t *testing.T) {
	for _, bad := range badSIDs {
		for _, agent := range []string{"claude", "codex"} {
			cmd := ansaResumeCommand(agent, bad, "")
			if strings.Contains(cmd, "sp1-pwned") || strings.Contains(cmd, "id`") || strings.Contains(cmd, "skip-permissions") || !strings.Contains(cmd, agentSessionIDRefusal) {
				t.Errorf("%s sid %q:\n%s", agent, bad, cmd)
			}
		}
	}
	if cmd := ansaResumeCommand("claude", goodSID, ""); !strings.Contains(cmd, "claude --resume "+goodSID) {
		t.Errorf("a valid id must still resume:\n%s", cmd)
	}
}

func TestPlanRestoreDropsInvalidSessionIDs(t *testing.T) {
	m := &sessionManifest{Tabs: []manifestTab{{Lanes: []manifestLane{{Stacks: []manifestStack{{Panes: []manifestPane{
		{ID: "pa", Meta: map[string]string{metaClaudeSessionID: goodSID + "; touch /tmp/sp1-pwned", "task": "keep"}},
		{ID: "pb", Meta: map[string]string{metaCodexSessionID: "$(id)", metaClaudeSessionID: goodSID}},
	}}}}}}}}
	live := map[string]restoreLivePane{"pa": {}, "pb": {}}
	plan := planRestore(m, live, func(string, string) bool { return false }, func(string) bool { return false }, false)
	if _, ok := plan.meta["pa"][metaClaudeSessionID]; ok {
		t.Error("an invalid claude.session_id was planned")
	}
	if _, ok := plan.meta["pb"][metaCodexSessionID]; ok {
		t.Error("an invalid codex.session_id was planned")
	}
	if plan.meta["pa"]["task"] != "keep" || plan.meta["pb"][metaClaudeSessionID] != goodSID {
		t.Errorf("valid keys must still restore: %v", plan.meta)
	}
	notes := strings.Join(plan.skipped, "\n")
	if strings.Count(notes, "not a valid session id") != 2 || strings.Contains(notes, "sp1-pwned") {
		t.Errorf("skipped notes = %q", plan.skipped)
	}
}
