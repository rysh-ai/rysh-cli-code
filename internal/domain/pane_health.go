// SPDX-License-Identifier: Apache-2.0

package domain

// AGENT-HEALTH live keys: the pane actor reads them from the pane's claude
// transcript and adds them to live snapshots only, like the wait-sign keys:
// never to the durable meta or a persisted snapshot. They hold a flag, unix
// millis and short hashes of tool calls, never transcript text.
const (
	PaneMetaHealthTurn  = "health.turn"  // "open" while a turn is open, else absent
	PaneMetaHealthLast  = "health.last"  // unix millis of the transcript's last line, to the minute
	PaneMetaHealthCalls = "health.calls" // this turn's last tool calls as short hashes, oldest first, comma-separated
)

// IsHealthMetaKey reports whether k is one of the live-only health keys.
func IsHealthMetaKey(k string) bool {
	switch k {
	case PaneMetaHealthTurn, PaneMetaHealthLast, PaneMetaHealthCalls:
		return true
	}
	return false
}
