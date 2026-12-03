// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/usage"
)

func TestUsageHistoryHours24IsTheRollingDay(t *testing.T) {
	var b bytes.Buffer
	if err := runUsageHistory([]string{"usage", "history", "--hours", "24"}, usageFixture(t), &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "last 24 h since 2026-11-21T12:00:00Z") {
		t.Fatalf("want the rolling 24 h header:\n%s", b.String())
	}
	for _, bad := range [][]string{{"usage", "history", "--hours", "5"}, {"usage", "history", "--hours", "24", "--days", "7"}} {
		if err := runUsageHistory(bad, usageFixture(t), &b); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestUsageLimitsCommand(t *testing.T) {
	var b bytes.Buffer
	if err := runUsageHistory([]string{"usage", "limits"}, usageFixture(t), &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "no subscription limit readings") {
		t.Fatalf("limits output:\n%s", b.String())
	}
}

// The config's usage.pricing reaches the CLI view, not only the session.
func TestConfigPricesApplyToTheCLIView(t *testing.T) {
	defer usage.SetOverrides(nil)
	applyUsagePricing(map[string]config.UsagePriceOverride{"claude-opus-4-8": {In: 1, Out: 1}})
	var b bytes.Buffer
	if err := runUsageHistory([]string{"usage", "history", "--json"}, usageFixture(t), &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `"list_cost_micro_usd": 1100`) {
		t.Fatalf("want 1000 in + 100 out at $1/1M = 1100 µUSD:\n%s", b.String())
	}
}
