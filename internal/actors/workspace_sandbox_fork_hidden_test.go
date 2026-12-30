// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
)

// 0.2.38 (boat, 2026-12-28): fork moved to 0.2.39. ##sandbox fork keeps working
// for a server that has it, but neither the help nor the usage names it.
func TestSandboxHelpDoesNotNameFork(t *testing.T) {
	s, ok := lookupRyshCommand("sandbox")
	if !ok {
		t.Fatal("##sandbox is not a command")
	}
	texts := append(append([]string{hostedUsage}, hostedForms...), s.help...)
	for _, line := range texts {
		if strings.Contains(strings.ToLower(line), "fork") {
			t.Errorf("names fork: %s", strings.TrimSpace(line))
		}
	}
	if !strings.Contains(strings.Join(texts, "\n"), "snapshot") {
		t.Error("snapshots are no longer named")
	}
}
