// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
)

// withAgentBinary sets the rysh binary the launch lines name for the rest of
// the test, and restores it: a test that set it and left it (an absent
// /opt/rysh/bin/rysh) sent every later prompt line in the same process down
// the no-binary fallback (cli-core: -count=2 leak).
func withAgentBinary(t *testing.T, p string) {
	t.Helper()
	old := agentenv.Binary()
	agentenv.SetBinaryForTest(p)
	t.Cleanup(func() { agentenv.SetBinaryForTest(old) })
}

func TestWithAgentBinaryRestoresIt(t *testing.T) {
	before := agentenv.Binary()
	t.Run("set", func(t *testing.T) {
		withAgentBinary(t, "/opt/rysh/bin/rysh")
		if got := agentenv.Binary(); got != "/opt/rysh/bin/rysh" {
			t.Fatalf("Binary() = %q inside", got)
		}
	})
	if got := agentenv.Binary(); got != before {
		t.Errorf("Binary() = %q after the test, want %q back", got, before)
	}
}
