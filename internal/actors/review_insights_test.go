// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/review"
)

// TEAM-INSIGHTS cli part: a merge the daemon made is handed to the usage
// ledger as one canonical PR URL (the ledger keeps only its hash); a refused
// or failed merge, or no ledger, hands nothing.
func TestMergedPRGoesToTheLedgerSink(t *testing.T) {
	s := &reviewService{}
	s.noteMerged(review.MergeResult{Merged: true, Repo: "acme/app", PR: 42}) // no sink: nothing, no panic
	var got []string
	s.setMergedSink(func(url string, at time.Time) { got = append(got, url) })
	s.noteMerged(review.MergeResult{Merged: false, Repo: "acme/app", PR: 41})
	s.noteMerged(review.MergeResult{Merged: true, Repo: "", PR: 40})
	s.noteMerged(review.MergeResult{Merged: true, Repo: "acme/app", PR: 42})
	if len(got) != 1 || got[0] != "https://github.com/acme/app/pull/42" {
		t.Fatalf("sink got %q", got)
	}
}
