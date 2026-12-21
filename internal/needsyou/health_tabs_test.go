// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// Agent panes with health keys become samples (turn, last output, calls, wait,
// usage limit); panes without them and mirror tabs are skipped; no title text.
func TestHealthSamplesFromTabs(t *testing.T) {
	last := time.Date(2026, 12, 5, 21, 0, 0, 0, time.UTC)
	ms := "1796504400000"
	if got := last.UnixMilli(); got != 1796504400000 {
		t.Fatalf("fixture time = %d", got)
	}
	tabs := []domain.TabSnapshot{
		tabWith("t1",
			domain.PaneSnapshot{ID: "agent-open-0001", GivenName: "builder", Title: "claude SECRET-TITLE", Meta: map[string]string{
				domain.PaneMetaHealthTurn: "open", domain.PaneMetaHealthLast: ms, domain.PaneMetaHealthCalls: "aaaaaaaaaaaaaaaa,bbbbbbbbbbbbbbbb"}},
			domain.PaneSnapshot{ID: "agent-wait-0002", Meta: map[string]string{
				domain.PaneMetaHealthLast: ms, domain.PaneMetaWaitSign: "shell", domain.PaneMetaUsageLimit: "claude"}},
			domain.PaneSnapshot{ID: "plain-shell-0003", Meta: map[string]string{}},
		),
		tabWith("mirror:remote:devbox:t9", domain.PaneSnapshot{ID: "remote-0004", Meta: map[string]string{
			domain.PaneMetaHealthTurn: "open", domain.PaneMetaHealthLast: ms}}),
	}
	got := HealthSamplesFromTabs(tabs)
	if len(got) != 2 {
		t.Fatalf("samples = %+v, want the 2 local agent panes", got)
	}
	a, b := got[0], got[1]
	if a.ID != "agent-open-0001" || a.Name != "builder" || !a.TurnOpen || !a.OutputAt.Equal(last) ||
		len(a.ToolCalls) != 2 || a.Waiting != "" || a.UsageLimited {
		t.Errorf("open agent = %+v", a)
	}
	if b.ID != "agent-wait-0002" || b.TurnOpen || b.Waiting != "shell" || !b.UsageLimited || b.Name != "agent-wa" {
		t.Errorf("waiting agent = %+v", b)
	}
}
