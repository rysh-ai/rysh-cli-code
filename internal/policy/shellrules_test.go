// SPDX-License-Identifier: Apache-2.0

package policy

import "testing"

// CURSOR-GOV (design 137): a deny rule refuses even where approval.always_gate
// also names bash. EvaluateToolApproval checks always_gate first, which is
// right for a gate that only asks; the hook must not turn a refusal into a
// question a human might approve.
func TestShellRulesDenyBeatsAsk(t *testing.T) {
	for name, r := range map[string]ShellRules{
		"project gate": {Version: 1, AlwaysGate: []string{"bash"}, BashDeny: []string{"*rm -rf*"}},
		"org gate":     {Version: 1, OrgActive: true, OrgAlwaysGate: []string{"bash"}, BashDeny: []string{"*rm -rf*"}},
	} {
		if v, id := r.Verdict("rm -rf /tmp/x"); v != ShellDeny || id != "bash.deny[0]" {
			t.Errorf("%s: rm -rf = %v %q, want deny by bash.deny[0]", name, v, id)
		}
		if v, _ := r.Verdict("ls"); v != ShellAsk {
			t.Errorf("%s: ls = %v, want ask", name, v)
		}
	}
}
