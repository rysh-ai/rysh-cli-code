// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"testing"
	"time"
)

// MORNING-REPORT step 2 r2 (security-lead-rysh-code row 15854 LOW-2): a
// digest goes out only for a date later than the last one sent, and only for
// local today or yesterday, so a rewritten marker cannot make a flood.
func TestDigestSentOnlyForANewerRecentDate(t *testing.T) {
	loc := time.FixedZone("UTC+3", 3*3600)
	now := time.Date(2026, 12, 6, 0, 30, 0, 0, loc)
	cases := []struct {
		marker, last string
		want         bool
	}{
		{"2026-12-06", "2026-12-05", true},  // today, newer
		{"2026-12-05", "2026-12-04", true},  // yesterday, newer
		{"2026-12-05", "", true},            // nothing sent yet
		{"2026-12-06", "2026-12-06", false}, // already sent
		{"2026-12-05", "2026-12-06", false}, // older than the last sent (marker flipped back)
		{"2026-12-04", "2026-12-01", false}, // two days ago
		{"2026-12-07", "2026-12-06", false}, // tomorrow
		{"2031-01-01", "2026-12-06", false}, // far future
		{"", "2026-12-05", false},
	}
	for _, c := range cases {
		if got := digestToSend(c.marker, c.last, now); got != c.want {
			t.Errorf("digestToSend(%q, last %q) = %v, want %v", c.marker, c.last, got, c.want)
		}
	}
	// Flipping the marker between two dates sends each at most once.
	last, sent := "2026-12-05", 0
	for _, m := range []string{"2026-12-06", "2026-12-05", "2026-12-06", "2026-12-05"} {
		if digestToSend(m, last, now) {
			last, sent = m, sent+1
		}
	}
	if sent != 1 {
		t.Errorf("a flipping marker sent %d digests, want 1", sent)
	}
}
