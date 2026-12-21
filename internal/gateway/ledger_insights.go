// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"sort"
	"time"

	sharedmsg "github.com/rysh-ai/rysh-cli-shared/msg"
)

// TEAM-INSIGHTS cli part (sprint 0.2.30 row C; rysh-server out/team-insights-design.md "Wire"): this
// machine's pane-active seconds per UTC day and the PRs its daemon merged ride the usage batch under the
// same gates as the model days (governance on AND the admin's history setting on). A merged PR leaves as
// the sha256 of its URL and the UTC day, so the server can count it once. The hash is not anonymous: anyone
// who guesses a public PR URL can confirm it (security-lead-rysh-code 15762 MED-1).

// SetActivitySource installs what builds this machine's pane-active seconds
// per UTC day for the last n days. Call before Start.
func (c *LedgerClient) SetActivitySource(fn func(days int) []sharedmsg.GatewayActivityDay) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.activitySource = fn
	c.mu.Unlock()
}

// RecordMergedPR notes a PR this daemon merged. Only an http(s) URL with a
// host counts; only its hash and the UTC day are kept, and only while history
// upload is on.
func (c *LedgerClient) RecordMergedPR(prURL string, at time.Time) {
	if c == nil || !c.Enabled() {
		return
	}
	u, err := url.Parse(prURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return
	}
	h := sha256.Sum256([]byte(prURL))
	pr := sharedmsg.GatewayMergedPR{Date: at.UTC().Format("2006-01-02"), URLHash: hex.EncodeToString(h[:])}
	c.mu.Lock()
	if c.historyOn {
		c.pendingPRs = append(c.pendingPRs, pr)
	}
	c.mu.Unlock()
}

// takeMergedPRs removes up to MaxMergedPRsPerBatch queued PRs, oldest first;
// the rest wait for the next batch. Caller holds c.mu.
func (c *LedgerClient) takeMergedPRs() []sharedmsg.GatewayMergedPR {
	n := len(c.pendingPRs)
	if n > sharedmsg.MaxMergedPRsPerBatch {
		n = sharedmsg.MaxMergedPRsPerBatch
	}
	if n == 0 {
		return nil
	}
	out := append([]sharedmsg.GatewayMergedPR(nil), c.pendingPRs[:n]...)
	c.pendingPRs = c.pendingPRs[n:]
	if len(c.pendingPRs) == 0 {
		c.pendingPRs = nil
	}
	return out
}

// capActivityDays keeps one row per day within bounds, newest days last, at
// most historyFirstDays rows.
func capActivityDays(in []sharedmsg.GatewayActivityDay) []sharedmsg.GatewayActivityDay {
	var out []sharedmsg.GatewayActivityDay
	for _, d := range in {
		if d.ActiveSeconds < 0 || d.ActiveSeconds > sharedmsg.MaxActiveSecondsPerDay {
			continue
		}
		if _, err := time.Parse("2006-01-02", d.Date); err != nil {
			continue
		}
		out = append(out, d)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	if len(out) > historyFirstDays {
		out = out[len(out)-historyFirstDays:]
	}
	return out
}
