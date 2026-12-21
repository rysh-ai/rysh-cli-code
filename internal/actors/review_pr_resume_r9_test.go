// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
)

// N-5 r9: plan-first on in a reviewer pane with no agent running restarts
// nothing, so only its own refusal keeps the next start from writing a gate
// without the read root (a recorded reviewer session counts, mark or not).
func TestPlanFirstOnIsRefusedInAnIdleReviewerPane(t *testing.T) {
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	_, state := rvState(t)
	for _, p := range rvPanes()[:2] {
		tr := &fakeAnsaTransport{panes: []ansaPane{p}}
		m := &pfMeta{}
		var out strings.Builder
		err := planFirstCommandVia(&out, &ansaRouter{tr: tr, reviewState: state}, m.setMeta, func() string { return "2026-12-05T23:50:00Z" }, "other", []string{"plan-first", "on", p.ID})
		if err == nil || len(m.set) != 0 || len(tr.delivered) != 0 {
			t.Errorf("plan-first on for the idle %s pane: err %v, meta %v, delivered %d\n%s", p.ID, err, m.set, len(tr.delivered), out.String())
		}
	}
}
