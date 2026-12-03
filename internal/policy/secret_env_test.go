// SPDX-License-Identifier: Apache-2.0

package policy

import "testing"

// E1-CX: `agents: secret_env: false` turns exec-clean --secret-env off; an
// org file that turns it off wins over a project that leaves it on.
func TestAgentsSecretEnvOff(t *testing.T) {
	for doc, want := range map[string]bool{
		"agents:\n  secret_env: false\n": true,
		"agents:\n  secret_env: true\n":  false,
		"proxy:\n  required: false\n":    false,
	} {
		p := Load(dirWith(t, doc))
		if p.Err != nil || p.SecretEnvOff != want {
			t.Errorf("%q: SecretEnvOff = %v (err %v), want %v", doc, p.SecretEnvOff, p.Err, want)
		}
	}
	org := LoadOrg(writeOrgPolicyFile(t, "agents:\n  secret_env: false\n"))
	proj := Load(dirWith(t, "agents:\n  secret_env: true\n"))
	if m := Merge(org, proj); !m.SecretEnvOff {
		t.Error("the project file switched the org's secret_env off back on")
	}
}

func dirWith(t *testing.T, doc string) string {
	t.Helper()
	d := t.TempDir()
	writePolicyFile(t, d, doc)
	return d
}
