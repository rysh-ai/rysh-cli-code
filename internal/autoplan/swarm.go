// SPDX-License-Identifier: Apache-2.0

package autoplan

import (
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
)

// SWARM b (sprint 0.2.30 row D, design 141): the pieces `##swarm` needs around
// SplitGoal and CreateTasks: the command's words, the merger that starts only
// when every part is done, the scope check it reports, and the one review it
// hands to.

// Swarm size limits (design 141 §2): the 16-member fleet cap leaves room for a
// merger and a reviewer.
const (
	SwarmMinParts = 2
	SwarmMaxParts = 8
)

// SwarmUsage is the command's usage line.
const SwarmUsage = "##swarm <n 2..8> [--review <who>] <prompt>"

// SwarmArgs is `##swarm <n> [--review <who>] <prompt>` read.
type SwarmArgs struct {
	N      int
	Review string
	Goal   string
}

// ParseSwarmArgs reads the command's words.
func ParseSwarmArgs(args []string) (SwarmArgs, error) {
	if len(args) == 0 {
		return SwarmArgs{}, errors.New("usage: " + SwarmUsage)
	}
	n, err := strconv.Atoi(args[0])
	if err != nil || n < SwarmMinParts || n > SwarmMaxParts {
		return SwarmArgs{}, fmt.Errorf("n must be %d..%d (usage: %s)", SwarmMinParts, SwarmMaxParts, SwarmUsage)
	}
	a := SwarmArgs{N: n}
	rest := args[1:]
	if len(rest) > 0 && rest[0] == "--review" {
		if len(rest) < 2 || strings.TrimSpace(rest[1]) == "" {
			return SwarmArgs{}, errors.New("--review needs who reviews (usage: " + SwarmUsage + ")")
		}
		a.Review, rest = rest[1], rest[2:]
	}
	a.Goal = strings.TrimSpace(strings.Join(rest, " "))
	if a.Goal == "" {
		return SwarmArgs{}, errors.New("no prompt (usage: " + SwarmUsage + ")")
	}
	return a, nil
}

// MergeReady says whether the merger may start: every part task is done.
func MergeReady(partIDs []string, state func(id string) string) bool {
	if len(partIDs) == 0 {
		return false
	}
	for _, id := range partIDs {
		if state(id) != "done" {
			return false
		}
	}
	return true
}

// MergerTask is the merger's task: the merge job, each part's task and scope,
// the scope check, and the review it hands to (in this pane when none is named).
func MergerTask(s Split, partIDs []string, review string) (title, body string) {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nParts (merge each task's branch):\n", s.Merge)
	for i, pt := range s.Parts {
		id := "?"
		if i < len(partIDs) {
			id = partIDs[i]
		}
		fmt.Fprintf(&b, "- %s %s: done when %s; scope %s\n", id, pt.Title, pt.DoneWhen, strings.Join(pt.Scope, ", "))
	}
	b.WriteString("\nBefore merging a part, list what it changed (git diff --name-only against its base) and report every path outside its scope; never merge one silently.\n")
	b.WriteString("Run the tests each part's done-when names on the merged branch.\n")
	if review != "" {
		fmt.Fprintf(&b, "Then hand the merged result to one review: ##task handoff <this task> %s\n", review)
	} else {
		b.WriteString("Then review the merged result once in this pane: ##review diff\n")
	}
	return fmt.Sprintf("swarm merge: %d parts", len(s.Parts)), b.String()
}

// OutOfScope lists, sorted, the changed paths no scope covers; a path that
// leaves the repo is always out.
func OutOfScope(changed, scope []string) []string {
	var clean []string
	for _, sc := range scope {
		if c, err := cleanScope(sc); err == nil {
			clean = append(clean, c)
		}
	}
	var out []string
	for _, raw := range changed {
		p, err := cleanScope(raw)
		in := false
		if err == nil {
			for _, sc := range clean {
				if p == sc || strings.HasPrefix(p, sc+"/") {
					in = true
					break
				}
			}
		} else {
			p = path.Clean(strings.TrimSpace(raw))
		}
		if !in {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}
