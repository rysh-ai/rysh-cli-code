// SPDX-License-Identifier: Apache-2.0

package actors

// workspace_mcp_redact.go — E7-SRCH SR-4: the MCP read tools' text is
// redacted here, in the daemon, with the session's registered values, so
// those values never travel to the out-of-process MCP server.

import (
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

// mcpRedactKnown is every registered value this daemon redacts: the
// enumerable secrets of every tab and the workspace, and the workspace's
// known values (the set chatSearchEnv redacts with).
func (w *WorkspaceActor) mcpRedactKnown() []string {
	var known []string
	for _, k := range w.enumerableSecrets() {
		known = append(known, k.Value)
	}
	return append(known, w.knownSecretValues()...)
}

func (w *WorkspaceActor) handleCLIMCPRedact(m *msg.MsgCLIMCPRedact) *msg.MsgCLIResponse {
	return &msg.MsgCLIResponse{OK: true, Output: tools.RedactSecrets(m.Text, w.mcpRedactKnown())}
}
