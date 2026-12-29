// SPDX-License-Identifier: Apache-2.0

package domain

// "Needs you" attention (root-order-044 #3).
//
// A pane needs you when something in it is waiting on a human: a tool call
// held at the approval gate, an ask_user question, or an agent CLI (claude,
// codex, gemini) showing a permission or question prompt. The pane actor
// OBSERVES this; nothing declares it. The keys below are added to the pane's
// meta in live snapshots only. They are never written to the durable meta or
// to a persisted snapshot, because a "needs you" that survives a restart is a
// stale one.
const (
	PaneMetaAttention       = "attention"
	PaneMetaAttentionReason = "attention.reason"
	PaneMetaAttentionSince  = "attention.since" // unix millis

	// AttentionNeedsYou is the only value of PaneMetaAttention.
	AttentionNeedsYou = "needs_you"
	// AttentionNone is PaneSnapshot.Attention when nothing in the pane waits
	// on a human (SH-1 C2d); otherwise it holds one of the reasons below.
	AttentionNone = "none"

	AttentionReasonApproval = "approval" // a tool call held at the approval gate
	AttentionReasonQuestion = "question" // ask_user is waiting for an answer
	AttentionReasonPrompt   = "prompt"   // an agent CLI's prompt, seen on screen
	// AttentionReasonUsageLimit: claude or codex stopped at its vendor's usage
	// limit (0.2.19 W3). Only when rysh will not resume the pane itself.
	AttentionReasonUsageLimit = "usage-limit"
)

// Approve together (SHARED-PANES A3, TG-11): a together request held after the
// local yes, waiting for a watcher on the share. Live-only like the attention
// keys, and read by the app's share header only; the gate never reads it.
const (
	PaneMetaApprovalTogether      = "approval.together"
	PaneMetaApprovalTogetherUntil = "approval.together.until" // unix millis: the gate's own timeout

	// ApprovalTogetherWaiting is the only value of PaneMetaApprovalTogether.
	ApprovalTogetherWaiting = "waiting"
)

// IsApprovalTogetherMetaKey reports whether k is one of the live-only approve
// together keys.
func IsApprovalTogetherMetaKey(k string) bool {
	return k == PaneMetaApprovalTogether || k == PaneMetaApprovalTogetherUntil
}

// Usage limit (0.2.19 W3, W-G4). The first three keys are live-only, like the
// attention keys: a limit seen before a restart is a stale one. The resume keys
// are the driver's choice and persist.
const (
	PaneMetaUsageLimit      = "usage_limit"          // the vendor: claude | codex | gemini
	PaneMetaUsageLimitReset = "usage_limit.reset_at" // unix millis; absent when the screen did not say
	PaneMetaUsageLimitSince = "usage_limit.since"    // unix millis

	PaneMetaUsageLimitResume     = "usage_limit.resume"      // "on": rysh resumes the pane after the reset
	PaneMetaUsageLimitResumeText = "usage_limit.resume_text" // what it types; default "continue"

	// LIMIT-ROTATE (design 135): the driver's ordered list of agents the pane
	// may continue on at a limit, and whether the hand-over carries the screen.
	PaneMetaUsageLimitRotate        = "usage_limit.rotate"         // "codex:gpt-5.5,cursor"
	PaneMetaUsageLimitRotateContext = "usage_limit.rotate_context" // "screen" (default) | "none"

	// What a rotation replaced, so ##limit back can resume it.
	PaneMetaUsageLimitRotatedFrom  = "usage_limit.rotated_from"     // the source kind: claude | codex
	PaneMetaUsageLimitRotatedSID   = "usage_limit.rotated_sid"      // the source session id
	PaneMetaUsageLimitRotatedModel = "usage_limit.rotated_model"    // the source agent.model, may be empty
	PaneMetaUsageLimitRotatedAt    = "usage_limit.rotated_at"       // unix millis
	PaneMetaUsageLimitRotatedReset = "usage_limit.rotated_reset_at" // unix millis; absent when unknown
	PaneMetaUsageLimitRotatedHead  = "usage_limit.rotated_head"     // git HEAD at the switch, may be empty
)

// Usage window (USAGE-BAR, design 129): how full a pane's subscription window
// was when its CLI last recorded it, before any hit (Codex only today). A
// reading is never a hit: it never sets PaneMetaUsageLimit. Live-only.
const (
	PaneMetaUsageWindowPct   = "usage_limit.pct"             // whole percent 0-100 of the fullest window
	PaneMetaUsageWindow      = "usage_limit.window"          // "5h", "wk", ...
	PaneMetaUsageWindowReset = "usage_limit.window_reset_at" // unix millis
	PaneMetaUsageWindowRead  = "usage_limit.read_at"         // unix millis of the reading
)

// IsUsageLimitLiveKey reports whether k is one of the live-only usage-limit keys.
func IsUsageLimitLiveKey(k string) bool {
	switch k {
	case PaneMetaUsageLimit, PaneMetaUsageLimitReset, PaneMetaUsageLimitSince,
		PaneMetaUsageWindowPct, PaneMetaUsageWindow, PaneMetaUsageWindowReset, PaneMetaUsageWindowRead:
		return true
	}
	return false
}

// PaneNeedsYou reports whether meta says the pane needs you, and why. Only the
// exact value counts: anything else is "no".
func PaneNeedsYou(meta map[string]string) (reason string, ok bool) {
	if meta[PaneMetaAttention] != AttentionNeedsYou {
		return "", false
	}
	return meta[PaneMetaAttentionReason], true
}

// IsAttentionMetaKey reports whether k is one of the attention keys.
func IsAttentionMetaKey(k string) bool {
	switch k {
	case PaneMetaAttention, PaneMetaAttentionReason, PaneMetaAttentionSince:
		return true
	}
	return false
}

// PaneSnapshot.PermissionMode values (SH-1 C2d).
const (
	// PermissionModeBypass: the agent was started with a flag that turns its
	// permission prompts off (--dangerously-skip-permissions and the like).
	PermissionModeBypass = "bypass"
	// PermissionModeDefault: rysh saw the agent's start line and it holds no
	// such flag and no settings override. The agent's own settings files are
	// not read, so default is no promise (PM-1): treat it like unknown when
	// warning the owner.
	PermissionModeDefault = "default"
	// PermissionModeUnknown: rysh cannot see how the agent was started.
	PermissionModeUnknown = "unknown"
)
