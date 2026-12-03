// SPDX-License-Identifier: Apache-2.0

package usage

import "strings"

// ContextWindow is a model's context window in tokens, for the pane meter's
// fill (SC-E6). Only families whose window is known are listed; any other
// model reports false and the meter shows tokens without a percentage rather
// than a guessed one. Claude's 200k is the standard window: a pane using a
// larger beta window can show a fill over 100 %, which the meter then omits.
func ContextWindow(model string) (int64, bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(m, "claude-"):
		return 200_000, true
	case strings.HasPrefix(m, "gpt-4o"):
		return 128_000, true
	}
	return 0, false
}
