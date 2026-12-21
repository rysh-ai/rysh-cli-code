// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"testing"
)

// TEAM-INSIGHTS manager page: with no ledger (governance off) the workspace
// says so, and the web route answers 503 instead of 502.
func TestInsightsReplyWithoutLedgerIsNoUpstream(t *testing.T) {
	r := insightsReply(context.Background(), nil, 2)
	if !r.NoUpstream || r.Error == "" || r.Status != 0 || len(r.Body) != 0 {
		t.Fatalf("reply = %+v, want NoUpstream with an error and no body", r)
	}
}
