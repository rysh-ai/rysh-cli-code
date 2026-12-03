// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// T3-6b: ##cost history shows today's per-pane budgets next to the history,
// with the use against each ceiling and whether the proxy now stops the pane
// (design 001 section 4.4: a dialect 429 at the ceiling).
func TestCostHistoryShowsPaneBudgetsAndWhichAreStopped(t *testing.T) {
	w, got, release := costHistoryWorkspace(t)
	orig := readBudgets
	t.Cleanup(func() { readBudgets = orig })
	readBudgets = func(*msg.NATSPublisher) []msg.UsageCeiling {
		return []msg.UsageCeiling{
			{PaneID: "pane-over-1234", CeilingTokens: 1000, SpentTokens: 1200},
			{PaneID: "pane-under-5678", CeilingMicroUSD: 5_000_000, SpentMicroUSD: 1_000_000},
		}
	}
	var out strings.Builder
	w.handleCostCommand(&out, "pA", []string{"history", "7"})
	close(release)
	var text string
	select {
	case text = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the table never reached the pane")
	}
	if !strings.Contains(text, "claude-opus-4-8") {
		t.Fatalf("the history table is gone:\n%s", text)
	}
	i := strings.Index(text, "budgets today")
	if i < 0 {
		t.Fatalf("no budgets section after the history:\n%s", text)
	}
	section := text[i:]
	var over, under string
	for _, l := range strings.Split(section, "\n") {
		switch {
		case strings.Contains(l, "pane-ove"):
			over = l
		case strings.Contains(l, "pane-und"):
			under = l
		}
	}
	if !strings.Contains(over, "120%") || !strings.Contains(over, "STOPPED") {
		t.Errorf("a pane past its token ceiling must read 120%% and STOPPED: %q", over)
	}
	if !strings.Contains(under, "$1.00") || !strings.Contains(under, "$5.00") || !strings.Contains(under, "20%") || strings.Contains(under, "STOPPED") {
		t.Errorf("a pane under its estimated-cost ceiling: want $1.00 / $5.00 (20%%), not STOPPED: %q", under)
	}
}

// No ceiling anywhere: no budgets section, the history stays as it was.
func TestCostHistoryWithoutBudgetsAddsNoSection(t *testing.T) {
	w, got, release := costHistoryWorkspace(t)
	orig := readBudgets
	t.Cleanup(func() { readBudgets = orig })
	readBudgets = func(*msg.NATSPublisher) []msg.UsageCeiling { return nil }
	var out strings.Builder
	w.handleCostCommand(&out, "pA", []string{"history", "7"})
	close(release)
	select {
	case text := <-got:
		if strings.Contains(text, "budgets today") {
			t.Errorf("a budgets section with no ceilings set:\n%s", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the table never reached the pane")
	}
}
