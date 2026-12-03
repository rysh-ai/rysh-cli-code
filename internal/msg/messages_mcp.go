// SPDX-License-Identifier: Apache-2.0

package msg

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"time"
)

// Messages for `rysh mcp serve` (design 067): an outside MCP client driving a
// running session. Reads use the existing snapshot, VT and board-query
// subjects; these two exist for the writes, which must pass the same gates as
// a human-typed command.

// MsgCLIMCPGate asks the WorkspaceActor whether one MCP-initiated write may
// run, and records the attempt in the session's MCP audit log.
//
// The workspace answers from ITS loaded policy (project file merged with the
// org or central file) — the daemon's view, not a copy the MCP process loaded
// on its own. A refusal comes back as MsgCLIResponse{OK:false} naming the rule.
// Nothing is auto-approved. A gated call fails, unless it sets WaitApproval
// (T3-5b): then a call an approval.always_gate rule holds raises an approval
// pane in the session and waits for the human there; an approval comes back
// as OK with Output = MCPGateDigest of the call that was shown. A daemon that
// predates this message does not answer it, so the call fails too (fail
// closed).
type MsgCLIMCPGate struct {
	// Tool is the MCP tool name ("send_input"); policy rules see it as
	// "mcp_<tool>", so `approval.always_gate: ["mcp_*"]` gates every MCP write.
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args,omitempty"`
	// Target is a short label for the audit line (pane id, humanoid/channel).
	Target string `json:"target,omitempty"`
	// ShellCommand is set for a shell-mode send_input. It is evaluated as a
	// bash call as well, so bash.deny rules apply to what would be typed.
	ShellCommand string `json:"shell_command,omitempty"`
	// Caller says who asked, for the audit line: "mcp" (stdio, hosted agent
	// API) or "mcp-http" (`rysh mcp serve --http`, any local token holder).
	Caller string `json:"caller"`
	// WaitApproval asks the daemon to wait for the human instead of refusing
	// a held call at once (send_input and stop_pane only; never for a
	// bash.deny match, a broken or blocked policy).
	WaitApproval bool `json:"wait_approval,omitempty"`
}

// MCPApprovalWaitMax bounds how long one MCP approval may stay open; the
// gate request itself is given this plus a margin.
const MCPApprovalWaitMax = 300 * time.Second

// MCPGateDigest names one MCP write exactly: the tool, the target pane, its
// arguments as sent and the shell line, each length-prefixed so no two writes
// share a digest.
// The approval pane shows it and the daemon answers an approval with it; the
// MCP server runs the call only if its own digest matches (AW-2).
func MCPGateDigest(tool, target string, args []byte, shell string) string {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(tool), []byte(target), args, []byte(shell)} {
		h.Write([]byte(strconv.Itoa(len(part)) + ":"))
		h.Write(part)
	}
	return "sha256=" + hex.EncodeToString(h.Sum(nil))
}

// MsgCLIMCPRedact asks the WorkspaceActor to redact text an MCP read tool is
// about to return (E7-SRCH SR-4), as it redacts chat output: SecretNAT
// detectors plus the session's registered values, credential-shaped lines
// withheld. Answered with MsgCLIResponse{OK:true, Output: the redacted text}.
// The registered values never leave the daemon. A daemon that predates this
// message does not answer it, so the read fails (fail closed).
type MsgCLIMCPRedact struct {
	Text string `json:"text"`
}

// MsgHumanoidMCPSend asks a humanoid to send one message on one of its
// channels on behalf of an MCP client. The humanoid applies the channel's
// ai|human governance: in human mode the message becomes a pending draft the
// owner approves by typing "send" in the humanoid's pane; it is never sent.
// Sent as a request to rysh.humanoid.{name}.inbox; answered with
// MsgHumanoidMCPSendReply.
type MsgHumanoidMCPSend struct {
	ChannelType string `json:"channel_type"`
	RecipientID string `json:"recipient_id"`
	Content     string `json:"content"`
	ThreadID    string `json:"thread_id,omitempty"`
}

// MsgHumanoidMCPSendReply says what happened: "sent", "drafted" (human
// governance; nothing left rysh), or an error.
type MsgHumanoidMCPSendReply struct {
	Outcome    string `json:"outcome,omitempty"`
	Governance string `json:"governance,omitempty"`
	Queued     int    `json:"queued,omitempty"` // drafts awaiting the owner, this one included
	Error      string `json:"error,omitempty"`
}
