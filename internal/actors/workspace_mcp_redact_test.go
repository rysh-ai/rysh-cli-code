// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// A registered value, not token-shaped: only the known-value pass can catch it.
const mcpRedactFakeKnown = "plum-orchard-registered-value"

func TestMCPRedactUsesTheSessionsRegisteredValues(t *testing.T) {
	w := &WorkspaceActor{workspaceName: "ws-main", sessionName: "sess",
		secrets: newSecretStore(nil, map[string]map[string]string{"ws-main": {"ORCHARD": mcpRedactFakeKnown}})}
	r := w.handleCLIMCPRedact(&msg.MsgCLIMCPRedact{Text: "deploy ok\nthe value is " + mcpRedactFakeKnown + "\nbye"})
	if !r.OK || strings.Contains(r.Output, "orchard") || !strings.Contains(r.Output, "deploy ok") || !strings.Contains(r.Output, "bye") {
		t.Fatalf("redacted = %+v", r)
	}
	if got := strings.Count(r.Output, "\n"); got != 2 {
		t.Fatalf("redaction changed the line count to %d:\n%s", got+1, r.Output)
	}
}
