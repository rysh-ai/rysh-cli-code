// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// claims (rr-order-211; 024 internal pilot DO-NOT-CLAIM): while hosted runs are
// allow-list only, `ry run --help` does not offer them. The flags still work;
// the help comes back with claims' words when there is a row for it.
func TestRunHelpDoesNotOfferHostedRuns(t *testing.T) {
	for _, s := range []string{"--hosted", "hosted runner", "--size"} {
		if strings.Contains(runUsage, s) {
			t.Errorf("run usage mentions %q", s)
		}
	}
	opts, err := parseRunArgs([]string{"--hosted", "--provider", "anthropic", "--model", "m", "--size", "default", "do x"})
	if err != nil || !opts.Hosted {
		t.Fatalf("--hosted no longer parses: %+v, %v", opts, err)
	}
}
