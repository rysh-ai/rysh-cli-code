// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// SH-1 C2 (defence in depth, SH-h): the fleet relay offers a
// ModeSubprotocolPrefix entry beside the token, and the stream is then held to
// that mode, even on the owner door. The relay's own allow lists stay the wall;
// this is the guest refusing the same frames again.
const ModeSubprotocolPrefix = "rysh-mode."

// Stream modes. modeNone is a stream the relay did not narrow.
const (
	modeNone    = ""
	modeWatch   = "watch"
	modeControl = "control"
)

// modeReads are the reads a watch or control stream may send (SH-i: panes and
// agents only).
var modeReads = map[string]bool{"visible_panes": true, "agent_list": true, "humanoid_list": true}

// modeInputs are what a control stream may send beside the reads, each with a
// pane id.
var modeInputs = map[string]bool{"submit_input": true, "raw_key_input": true, "agentic_cancel": true}

// modeAgentPrograms are the foreground programs that make a pane an agent pane
// for a control stream (SH-b, the relay's list). submit_input and raw_key_input
// reach only such a pane (C2b, 5b62aedb CB-1).
var modeAgentPrograms = map[string]bool{
	"claude": true, "codex": true, "gemini": true, "opencode": true, "aider": true, "cursor-agent": true,
}

// modeRawKeys are the raw keys a control stream may send, one per frame (SH-j):
// Enter, Tab, Backspace, a lone Esc and the arrows. No printable text.
var modeRawKeys = map[string]bool{
	"\r": true, "\t": true, "\x7f": true, "\x1b": true,
	"\x1b[A": true, "\x1b[B": true, "\x1b[C": true, "\x1b[D": true,
}

// modeInputModes are the submit_input modes a control stream may use (CB-2):
// shell only, which the pane types into its program (actors/pane_exec.go).
var modeInputModes = map[string]bool{"shell": true}

// modeTextOK reports whether a control stream's submit_input text may go on
// (SH-k mirror, CB-2/CB-3): no line whose first non-space character is #, !,
// @ or / (routeInput runs ##, ####, #<command>, @ and @@ before the mode; an
// agent runs a ! line as a shell command; a / line is an agent's own command,
// such as claude /permissions, which a sharee may not send, C2c CB-4a), no
// control byte other than tab, LF and CR (ESC and DEL included: they can edit
// the line after this check), and no Unicode format character (category Cf:
// zero-width space and joiner, BOM, soft hyphen, bidi controls, tags), which
// hides what a line says from whoever reads it (C2d LOW-5).
func modeTextOK(text string) bool {
	for _, b := range []byte(text) {
		if (b < 0x20 && b != '\t' && b != '\n' && b != '\r') || b == 0x7f {
			return false
		}
	}
	for _, c := range text {
		if unicode.Is(unicode.Cf, c) {
			return false
		}
	}
	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(line)
		if line != "" && strings.ContainsRune("#!@/", rune(line[0])) {
			return false
		}
	}
	return true
}

// streamMode reads the mode r offers. ok is false when it offers an unknown
// mode or more than one entry: the upgrade is refused (fails closed).
func streamMode(r *http.Request) (mode string, ok bool) {
	n := 0
	for _, line := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, p := range strings.Split(line, ",") {
			p = strings.TrimSpace(p)
			if !strings.HasPrefix(p, ModeSubprotocolPrefix) {
				continue
			}
			n++
			mode = strings.TrimPrefix(p, ModeSubprotocolPrefix)
		}
	}
	if n == 0 {
		return modeNone, true
	}
	return mode, n == 1 && (mode == modeWatch || mode == modeControl)
}

// modeAllows reports whether a stream in mode may send action with params, and
// when not, why (empty for the plain mode refusal). paneGate answers for a
// pane id: "" when a control stream may type into it, else why not; it is
// asked only for a control stream's submit_input or raw_key_input.
func modeAllows(mode, action string, params json.RawMessage, paneGate func(paneID string) string) (bool, string) {
	switch mode {
	case modeNone:
		return true, ""
	case modeWatch:
		return modeReads[action], ""
	case modeControl:
		if modeReads[action] {
			return true, ""
		}
		if !modeInputs[action] {
			return false, ""
		}
		var p struct {
			PaneID string `json:"pane_id"`
			Mode   string `json:"mode"`
			Data   string `json:"data"`
			Text   string `json:"text"`
		}
		if json.Unmarshal(params, &p) != nil || p.PaneID == "" {
			return false, ""
		}
		switch action {
		case "submit_input":
			if !modeInputModes[p.Mode] || !modeTextOK(p.Text) {
				return false, ""
			}
		case "raw_key_input":
			if k, err := base64.StdEncoding.DecodeString(p.Data); err != nil || !modeRawKeys[string(k)] {
				return false, ""
			}
		default:
			return true, ""
		}
		if why := paneGate(p.PaneID); why != "" {
			return false, why
		}
		return true, ""
	}
	return false, ""
}

// modeOwnerReasons are the attention values that say the owner must answer.
var modeOwnerReasons = map[string]bool{
	domain.AttentionReasonPrompt: true, domain.AttentionReasonQuestion: true,
	domain.AttentionReasonApproval: true, domain.AttentionReasonUsageLimit: true,
}

// controlPaneGate answers modeAllows' paneGate from a fresh structural
// snapshot: the pane's foreground program must be on modeAgentPrograms
// (C2b, SH-b); its attention must be exactly none (C2c CB-4c: a prompt, a
// question or an approval held at the gate is the owner's to answer; C2d
// CC-1/UK-3: no attention, as from an older daemon, or an unknown value is
// refused too); and its agent must not run with its permission prompts off
// (C2d UK-2). No snapshot or no such pane = refused.
func (s *Server) controlPaneGate(paneID string) string {
	snap := s.snapshotMessageStructural()
	if snap == nil {
		return "the session did not answer"
	}
	for i := range snap.Tabs {
		for p := range domain.PanesInTab(&snap.Tabs[i]) {
			if p.ID != paneID {
				continue
			}
			if p.Program == "" || !modeAgentPrograms[filepath.Base(p.Program)] {
				return "the pane is not an agent pane"
			}
			if _, needs := domain.PaneNeedsYou(p.Meta); needs || modeOwnerReasons[p.Attention] {
				return "the owner must answer this pane's prompt first"
			}
			if p.Attention != domain.AttentionNone {
				return "the session did not say whether this pane waits for its owner"
			}
			if p.PermissionMode == domain.PermissionModeBypass {
				return "the agent in this pane runs without permission prompts"
			}
			return ""
		}
	}
	return "no such pane"
}

// refuseByMode answers a command the stream's mode does not allow, to that
// client only, and audits it. why, when set, is said after the refusal.
func (s *Server) refuseByMode(c *wsClient, action, why string) {
	text := "this " + c.mode + " stream may not " + strings.ReplaceAll(action, "_", " ")
	if why != "" {
		text += ": " + why
	}
	if out, err := json.Marshal(map[string]any{"type": "command_refused", "data": map[string]any{
		"action": action, "need": c.mode + " mode", "error": text,
	}}); err == nil {
		c.trySend(out)
	}
	s.remoteAuditLog().Write(AuditEntry{Device: c.deviceID(), Route: c.route, Source: c.source, Action: "mode_denied", Result: "refused", Detail: action + " in " + c.mode + " mode"})
}
