// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"regexp"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// agentSessionIDRe is the only shape of session id rysh puts on an agent's
// command line ("claude --resume <id>", "claude --session-id <id>",
// "codex resume <id>"): a canonical 8-4-4-4-12 hex uuid. Stricter than
// uuid.Parse, which also takes {braces} and urn:uuid: forms. Claude ids and
// codex rollout ids are both uuids; pane ids (the claude fallback) are
// uuid.NewString().
var agentSessionIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// validAgentSessionID reports whether id may go on an agent command line (SP-1,
// security-lead ledger 319): a value from pane meta — which `##rysh restore
// <file>` can set — must never carry shell text into a resume.
func validAgentSessionID(id string) bool {
	return agentSessionIDRe.MatchString(id)
}

// agentSessionIDRefusal is what a pane shows instead of a resume when its
// stored session id is not a valid one. It never repeats the id.
const agentSessionIDRefusal = "rysh: not resuming this agent: its stored session id is not a valid id (see ##pane meta)"

func agentSessionIDRefusalCmd() string {
	return "printf '%s\\n' " + shellQuote(agentSessionIDRefusal)
}

// restorableMeta reports whether a pane meta key may be put back from a file
// (##rysh restore, the start-up heal), and why not. A file is not the pane's
// driver: what reaches a command line must pass its check (SP-1), and the
// resume-after-limit choice is never taken from a file (W3-1).
func restorableMeta(k, v string) (bool, string) {
	switch k {
	case metaClaudeSessionID, metaCodexSessionID:
		// Reserved at the sink (PM-3d), but a VALID id is still restored —
		// through the daemon's granted path — or a restart would lose the
		// pane's agent (session-persist).
		if !validAgentSessionID(strings.TrimSpace(v)) {
			return false, "is not a valid session id"
		}
		return true, ""
	case boatMetaSandbox, boatMetaPane:
		// Reserved (BP), but a well-formed link is restored — granted — or a
		// restart would forget that the pane's agent runs in Boat.
		if !boatLinkWellFormed(k, strings.TrimSpace(v)) {
			return false, "is not a well-formed Boat id"
		}
		return true, ""
	case reviewMetaPR:
		// Reserved, but a well-formed mark is restored — granted — or a
		// restored reviewer would lose the gate it is resumed under (N-5).
		if _, _, ok := reviewPRParseMark(strings.TrimSpace(v)); !ok {
			return false, "is not a well-formed reviewer mark"
		}
		return true, ""
	case domain.PaneMetaUsageLimitResume, domain.PaneMetaUsageLimitResumeText:
		return false, "is set by the pane's driver (##limit resume), never by a file"
	case domain.PaneMetaUsageLimitRotate, domain.PaneMetaUsageLimitRotateContext:
		return false, "is set by the pane's driver (##limit rotate), never by a file"
	case domain.PaneMetaUsageLimitRotatedFrom, domain.PaneMetaUsageLimitRotatedSID,
		domain.PaneMetaUsageLimitRotatedModel, domain.PaneMetaUsageLimitRotatedAt,
		domain.PaneMetaUsageLimitRotatedReset, domain.PaneMetaUsageLimitRotatedHead:
		// Reserved, but a well-formed record is restored (granted) or a
		// restart would lose the session ##limit back resumes.
		if !rotateRecordRestorable(k, v) {
			return false, "is not a well-formed rotation record"
		}
		return true, ""
	}
	if metaKeyReserved(k) != "" {
		// Reserved keys (the sandbox stamp, the agent profile) are set only by
		// their own command: a crafted snapshot must not set them (ledger 335
		// PM-1a).
		return false, "is reserved: set only by its own command, never by a file"
	}
	return true, ""
}
