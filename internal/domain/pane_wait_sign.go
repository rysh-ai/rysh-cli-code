// SPDX-License-Identifier: Apache-2.0

package domain

// Pane-title wait signs and message arrows (WAIT-SH, design 123). The pane
// actor reads them from the pane's claude transcript and adds them to live
// snapshots only, like the attention keys: never to the durable meta or a
// persisted snapshot. They hold a sign word, unix millis and pane ids or
// names, never transcript text.
const (
	PaneMetaWaitSign  = "wait.sign"  // shell | ask | allow | reply
	PaneMetaWaitSince = "wait.since" // unix millis
	PaneMetaWaitETA   = "wait.eta"   // millis; shell only, absent with no history
	PaneMetaWaitTo    = "wait.to"    // panes this pane messaged ("@name" or pane id), newest first, comma-separated
	PaneMetaWaitFrom  = "wait.from"  // panes that messaged this pane (pane id prefixes), newest first
)

// IsWaitSignMetaKey reports whether k is one of the live-only wait keys.
func IsWaitSignMetaKey(k string) bool {
	switch k {
	case PaneMetaWaitSign, PaneMetaWaitSince, PaneMetaWaitETA, PaneMetaWaitTo, PaneMetaWaitFrom:
		return true
	}
	return false
}
