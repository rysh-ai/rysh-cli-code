// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
)

// ACP-ANY profiles (built in, and from .rysh/agents.yaml) start through ##acp,
// so the org key refuses a typed --no-sandbox for them as for ##acp, before
// the pane is probed (security-lead-rysh-code F0 on MODE-CAP).
func TestOrgSandboxRequiredRefusesACPProfileNoSandbox(t *testing.T) {
	w := acpProfileWorkspace(t, gooseProfile)
	w.policy = managedAgentsWorkspace(t, "managed:\n  agents:\n    sandbox: required\n").policy
	for _, name := range []string{"goose", "kiro-acp"} {
		var out strings.Builder
		handled, err := w.runACPProfile(&out, "pane-1", name, []string{"--no-sandbox"})
		if !handled || err == nil || !strings.Contains(out.String(), "managed.agents.sandbox") || !strings.Contains(out.String(), "nothing was started") {
			t.Errorf("##%s --no-sandbox under managed.agents.sandbox: handled %v err %v\n%s", name, handled, err, out.String())
		}
	}
}
