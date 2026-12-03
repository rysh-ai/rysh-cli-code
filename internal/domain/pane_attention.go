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

	AttentionReasonApproval = "approval" // a tool call held at the approval gate
	AttentionReasonQuestion = "question" // ask_user is waiting for an answer
	AttentionReasonPrompt   = "prompt"   // an agent CLI's prompt, seen on screen
	// AttentionReasonUsageLimit: claude or codex stopped at its vendor's usage
	// limit (0.2.19 W3). Only when rysh will not resume the pane itself.
	AttentionReasonUsageLimit = "usage-limit"
)

// Usage limit (0.2.19 W3, W-G4). The first three keys are live-only, like the
// attention keys: a limit seen before a restart is a stale one. The resume keys
// are the driver's choice and persist.
const (
	PaneMetaUsageLimit      = "usage_limit"          // the vendor: claude | codex
	PaneMetaUsageLimitReset = "usage_limit.reset_at" // unix millis; absent when the screen did not say
	PaneMetaUsageLimitSince = "usage_limit.since"    // unix millis

	PaneMetaUsageLimitResume     = "usage_limit.resume"      // "on": rysh resumes the pane after the reset
	PaneMetaUsageLimitResumeText = "usage_limit.resume_text" // what it types; default "continue"
)

// IsUsageLimitLiveKey reports whether k is one of the live-only usage-limit keys.
func IsUsageLimitLiveKey(k string) bool {
	switch k {
	case PaneMetaUsageLimit, PaneMetaUsageLimitReset, PaneMetaUsageLimitSince:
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
