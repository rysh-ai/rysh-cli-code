// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"sort"
	"time"
)

// TEAM-INSIGHTS "agent hours" (sprint 0.2.30 row C): a transcript is one agent
// session, and each ActivitySlot in which it wrote a reply counts as that
// slot's length of active time. Two sessions busy in one slot count twice (two
// agents at work); a reply copied into a second transcript was already counted
// once by the readers' dedupe. Only the day and a number leave the machine.

// ActivitySlot is the unit of agent-active time.
const ActivitySlot = 5 * time.Minute

// ActivityDay is one UTC day's agent-active seconds on this machine.
type ActivityDay struct {
	Day     string `json:"day"`
	Seconds int64  `json:"active_seconds"`
}

// activity sums distinct (transcript, slot) pairs per day, oldest day first.
// Replies without a time or a transcript (OpenCode day sums) do not count.
func activity(rs []reply) []ActivityDay {
	type slot struct {
		src string
		n   int64
	}
	seen := map[slot]bool{}
	perDay := map[string]int64{}
	for _, rp := range rs {
		if rp.at.IsZero() || rp.src == "" {
			continue
		}
		k := slot{rp.src, rp.at.UTC().Unix() / int64(ActivitySlot/time.Second)}
		if seen[k] {
			continue
		}
		seen[k] = true
		perDay[rp.day] += int64(ActivitySlot / time.Second)
	}
	out := make([]ActivityDay, 0, len(perDay))
	for d, s := range perDay {
		out = append(out, ActivityDay{Day: d, Seconds: s})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day < out[j].Day })
	if len(out) == 0 {
		return nil
	}
	return out
}
