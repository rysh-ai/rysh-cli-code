// SPDX-License-Identifier: Apache-2.0

package msg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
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

// MCPGateArgs is the one form an MCP call's args take on both sides of the
// gate: what json.Marshal makes of a json.RawMessage, which is what
// MsgCLIMCPGate's JSON trip delivers to the daemon. That form is compact JSON
// with < > & U+2028 U+2029 written as \u escapes. The args are never decoded
// and re-encoded, so values, keys, key order and duplicate keys stay as sent
// (security-lead 15446 F-2). No args (empty or blank) is nil. Args that are
// not JSON are an error, never passed on raw (F-1).
func MCPGateArgs(args []byte) (json.RawMessage, error) {
	if len(bytes.TrimSpace(args)) == 0 {
		return nil, nil
	}
	if !json.Valid(args) {
		return nil, errors.New("the arguments are not JSON")
	}
	if err := mcpShowable(args); err != nil {
		return nil, err
	}
	wire, err := json.Marshal(json.RawMessage(args))
	if err != nil {
		return nil, err
	}
	bad := ""
	mcpEscapes(wire, func(hex string) {
		if !mcpWireEscapes[strings.ToLower(hex)] && !mcpControlEscape(hex) && bad == "" {
			bad = hex
		}
	})
	if bad != "" {
		// The approval pane shows the args as text: a character spelled as an
		// escape is one the human cannot read (security-lead 1565 MG-3).
		return nil, fmt.Errorf("the arguments spell a character as the escape u%s; send it as itself", bad)
	}
	return wire, nil
}

// mcpWireEscapes are the backslash-u escapes json.Marshal itself writes in
// MCPGateArgs (by hex, lower case). Args may hold no other, but for escapes
// of control characters (mcpControlEscape).
var mcpWireEscapes = map[string]bool{"003c": true, "003e": true, "0026": true, "2028": true, "2029": true}

// mcpControlEscape reports whether hex names a control character (Unicode
// Cc). JSON must escape those, they spell no word, and the card shows them as
// escapes, so an approved write may carry ESC or Ctrl-C (land AFFECTED
// caa39f9e, actors TestMCPApprovalTextIsEscaped).
func mcpControlEscape(hex string) bool {
	v, err := strconv.ParseUint(hex, 16, 32)
	return err == nil && unicode.Is(unicode.Cc, rune(v))
}

// mcpShownEscapes are the wire escapes the approval pane turns back into
// their characters. U+2028 and U+2029 stay escaped there, so they show as
// marks and never break a line (security-lead 1568 MG-4).
var mcpShownEscapes = map[string]string{"003c": "<", "003e": ">", "0026": "&"}

// mcpEscapes calls fn with the hex of each backslash-u escape inside a JSON
// string of valid JSON text b, in order; an escaped backslash is not one.
func mcpEscapes(b []byte, fn func(hex string)) {
	in := false
	for i := 0; i < len(b); i++ {
		switch c := b[i]; {
		case !in:
			in = c == '"'
		case c == '"':
			in = false
		case c == '\\' && i+1 < len(b) && b[i+1] == 'u' && i+6 <= len(b):
			fn(string(b[i+2 : i+6]))
			i += 5
		case c == '\\':
			i++
		}
	}
}

// mcpShowable refuses valid JSON text the approval pane cannot show truly:
// a key repeated inside one object, at any depth, as the pane would show
// both values while Go runs the last (security-lead 1565 MG-3; keys compare
// as decoded); and a Unicode format character (category Cf: bidi controls,
// zero-width, BOM, soft hyphen) in any key or string, which is invisible or
// reorders the text around it (1568 MG-4).
func mcpShowable(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		d, ok := tok.(json.Delim)
		if !ok {
			if str, ok := tok.(string); ok {
				return mcpNoFormatChar(str)
			}
			return nil
		}
		switch d {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return err
				}
				key, _ := k.(string)
				if err := mcpNoFormatChar(key); err != nil {
					return err
				}
				if seen[key] {
					return fmt.Errorf("the arguments repeat the key %q", key)
				}
				seen[key] = true
				if err := walk(); err != nil {
					return err
				}
			}
		case '[':
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
		}
		_, err = dec.Token()
		return err
	}
	return walk()
}

// mcpNoFormatChar refuses s if it holds a Unicode format character.
func mcpNoFormatChar(s string) error {
	for _, r := range s {
		if unicode.Is(unicode.Cf, r) {
			return fmt.Errorf("the arguments hold the invisible format character U+%04X; send the text without it", r)
		}
	}
	return nil
}

// MCPArgsShown is args as the approval pane shows them: the MCPGateArgs form
// with the < > & escapes json.Marshal wrote turned back into those
// characters, so a redirect reads as written (security-lead 15454 LOW-2);
// U+2028 and U+2029 stay escaped (1568 MG-4). Display only: the digest is
// over the MCPGateArgs form. Args MCPGateArgs refuses are shown as given.
func MCPArgsShown(args []byte) string {
	wire, err := MCPGateArgs(args)
	if err != nil {
		return string(args)
	}
	var out strings.Builder
	last := 0
	in := false
	for i := 0; i < len(wire); i++ {
		switch c := wire[i]; {
		case !in:
			in = c == '"'
		case c == '"':
			in = false
		case c == '\\' && i+1 < len(wire) && wire[i+1] == 'u' && i+6 <= len(wire):
			if ch, ok := mcpShownEscapes[strings.ToLower(string(wire[i+2:i+6]))]; ok {
				out.Write(wire[last:i])
				out.WriteString(ch)
				last = i + 6
			}
			i += 5
		case c == '\\':
			i++
		}
	}
	out.Write(wire[last:])
	return out.String()
}

// MCPGateDigest names one MCP write exactly: the tool, the target pane, its
// args in their MCPGateArgs form and the shell line, each length-prefixed so
// no two writes share a digest. Args that are not JSON have no digest (""),
// and both sides refuse a call without one.
// The approval pane shows it and the daemon answers an approval with it; the
// MCP server runs the call only if its own digest matches (AW-2). Before
// MCPGateArgs the two sides digested the args before and after the JSON trip,
// and every approved write holding a redirect was refused (T3-5b live run 2).
func MCPGateDigest(tool, target string, args []byte, shell string) string {
	args, err := MCPGateArgs(args)
	if err != nil {
		return ""
	}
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
