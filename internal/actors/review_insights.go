// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strconv"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/review"
)

// TEAM-INSIGHTS cli part (sprint 0.2.30 row C): a PR the daemon merged is
// handed to the usage ledger, which keeps only the URL's sha256 and the UTC
// day, and sends it only while the admin's history setting is on.

// setMergedSink installs where merged PRs go (the ledger's RecordMergedPR).
func (s *reviewService) setMergedSink(fn func(url string, at time.Time)) {
	s.mu.Lock()
	s.mergedSink = fn
	s.mu.Unlock()
}

// noteMerged hands a merged result to the sink as its canonical PR URL. A
// refused or failed merge, a result without a repo, or no sink hands nothing.
func (s *reviewService) noteMerged(res review.MergeResult) {
	if !res.Merged || res.Repo == "" || res.PR <= 0 {
		return
	}
	s.mu.Lock()
	fn := s.mergedSink
	s.mu.Unlock()
	if fn == nil {
		return
	}
	fn("https://github.com/"+res.Repo+"/pull/"+strconv.Itoa(res.PR), time.Now())
}
