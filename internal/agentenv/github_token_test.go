// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"strings"
	"testing"
)

// G3-1 (security-lead ledger 438, SC-C2): the review daemon's GitHub token
// names reach no agent pane on any path, the static env -u fallback included
// (codex, a host without exec-clean), so an agent cannot merge its own PR.
func TestReviewGitHubTokenNamesReachNoAgent(t *testing.T) {
	names := []string{"RYSH_GITHUB_TOKEN", "GITHUB_TOKEN", "GH_TOKEN"}
	var env []string
	for _, n := range names {
		env = append(env, n+"=fake")
	}
	env = append(env, "PATH=/usr/bin")
	paths := map[string][]string{
		"Filter claude":   Filter(env, Claude),
		"Filter codex":    Filter(env, Codex),
		"ForRunner codex": ForRunner(env, "codex"),
		"FilterStatic":    FilterStatic(env),
	}
	for path, got := range paths {
		for _, kv := range got {
			name, _, _ := strings.Cut(kv, "=")
			for _, n := range names {
				if name == n {
					t.Errorf("%s keeps %s", path, n)
				}
			}
		}
	}
	prefix := StaticPrefix()
	for _, n := range names {
		if !strings.Contains(prefix+" ", " -u "+n+" ") {
			t.Errorf("StaticPrefix does not unset %s", n)
		}
	}
}
