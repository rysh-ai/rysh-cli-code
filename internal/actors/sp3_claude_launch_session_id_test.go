// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
)

// SP-3 (security-lead, defence in depth): the claude launch line checks the
// session id like the resume builders do (SP-1). A non-uuid id is never typed
// into the shell; the pane gets the refusal line instead.
func TestClaudeLaunchRefusesAnInvalidSessionID(t *testing.T) {
	for _, bad := range badSIDs {
		line := claudeLaunchCommand(bad, "", "")
		if strings.Contains(line, "--session-id") || strings.Contains(line, bad) && bad != "" {
			t.Errorf("session id %q reached the launch line: %q", bad, line)
		}
		if !strings.Contains(line, "not a valid id") {
			t.Errorf("session id %q: want the refusal line, got %q", bad, line)
		}
	}
	if line := claudeLaunchCommand(goodSID, "", ""); !strings.Contains(line, "--session-id "+goodSID) {
		t.Errorf("a valid id must launch: %q", line)
	}
}
