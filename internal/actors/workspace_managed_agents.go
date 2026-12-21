// SPDX-License-Identifier: Apache-2.0

package actors

// ORG-POLICY a, daemon half: managed.agents.allowed (the org file only, like
// every managed key) names the agent pane kinds this workspace may start. It
// is checked where ##<kind> starts an agent and where a restore brings one
// back; a policy that does not load starts no agent.

import "strings"

// managedAgentRefusal is why the workspace policy does not let a pane start
// agent kind, or "". It reads the policy in force now, not the last applied
// one, so a policy that stopped loading refuses at once.
//
// A workspace with no loaded policy (a non-primary farm workspace never runs
// startGovernance) loads it here, org file included: no policy is never read
// as "any agent".
func (w *WorkspaceActor) managedAgentRefusal(kind string) string {
	p := w.policy
	if p == nil {
		p = w.loadPolicy()
	}
	r := p.ManagedRules()
	if r.Err != nil {
		return "cannot read the workspace policy, so no agent starts: " + r.Err.Error()
	}
	if r.AgentAllowed(kind) {
		return ""
	}
	if len(r.AgentsAllowed) == 0 {
		return "the workspace policy allows no agent panes (managed.agents.allowed is empty)"
	}
	return "the workspace policy allows only: " + strings.Join(r.AgentsAllowed, ", ") + " (managed.agents.allowed)"
}
