// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// ROUTE step 2: routed calls and their saving sum into the day's rollup; a
// negative saving is never kept.
func TestLedgerSumsRoutedSaving(t *testing.T) {
	c := newClient(t, &upstreamStub{now: time.Unix(1_700_000_000, 0)}, "0123456789abcdef0123456789abcdef")
	c.Record(msg.MsgUsageRecord{PaneID: "p1", Provider: "anthropic", InTokens: 10, RequestedModel: "claude-opus-4-8", RoutedSavingMicroUSD: 70})
	c.Record(msg.MsgUsageRecord{PaneID: "p1", Provider: "anthropic", InTokens: 10, RequestedModel: "claude-opus-4-8", RoutedSavingMicroUSD: 30})
	c.Record(msg.MsgUsageRecord{PaneID: "p1", Provider: "anthropic", InTokens: 10, RequestedModel: "claude-opus-4-8", RoutedSavingMicroUSD: -5})
	c.Record(msg.MsgUsageRecord{PaneID: "p1", Provider: "anthropic", InTokens: 10})
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) != 1 {
		t.Fatalf("rollups = %d, want 1", len(c.pending))
	}
	for _, r := range c.pending {
		if r.Calls != 4 || r.RoutedCalls != 3 || r.RoutedSavingMicroUSD != 100 {
			t.Fatalf("rollup calls %d routed %d saving %d, want 4, 3, 100", r.Calls, r.RoutedCalls, r.RoutedSavingMicroUSD)
		}
	}
}
