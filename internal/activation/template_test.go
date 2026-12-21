// SPDX-License-Identifier: Apache-2.0

package activation

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

// ONBOARD-2 (sprint 0.2.30 row E): starting an onboarding template reports one
// more fixed word, template:<name>, so M1 can count which template a new user
// started. The name list is fixed; anything else is refused before a request.
func TestActivationTemplateWordIsFromFixedList(t *testing.T) {
	want := []string{"review-my-pr", "fix-a-bug", "nightly-report"}
	if got := TemplateNames(); !slices.Equal(got, want) {
		t.Fatalf("TemplateNames() = %v, want %v", got, want)
	}
	for _, n := range want {
		if w, err := TemplateWord(n); err != nil || w != "template:"+n {
			t.Errorf("TemplateWord(%q) = %q, %v", n, w, err)
		}
	}
	for _, bad := range []string{"", "Fix-A-Bug", "fix-a-bug ", "template:fix-a-bug", "agent_pane", "../fix-a-bug", "fix-a-bug\n"} {
		if w, err := TemplateWord(bad); err == nil {
			t.Errorf("TemplateWord(%q) = %q, want refused", bad, w)
		}
	}

	f := newFake(t, http.StatusNoContent)
	r := reporter(t, nil)
	ctx, c := context.Background(), Conn{URL: f.srv.URL, Key: fakeKey}
	if out, err := r.ReportTemplate(ctx, c, "fix-a-bug"); out != Recorded || err != nil {
		t.Fatalf("first template report: %v %v", out, err)
	}
	var body map[string]any
	if f.calls != 1 || json.Unmarshal([]byte(f.bodies[0]), &body) != nil || len(body) != 1 || body["event"] != "template:fix-a-bug" {
		t.Fatalf("calls %d body %q, want exactly {\"event\":\"template:fix-a-bug\"}", f.calls, f.bodies)
	}
	// Once per server and word; the agent_pane marker is its own.
	if out, _ := r.ReportTemplate(ctx, c, "fix-a-bug"); out != Already || f.calls != 1 {
		t.Fatalf("second template report: %v, calls %d", out, f.calls)
	}
	if out, err := r.ReportAgentPane(ctx, c); out != Recorded || err != nil || f.calls != 2 {
		t.Fatalf("agent_pane after a template: %v %v, calls %d", out, err, f.calls)
	}
	// An unknown name sends nothing; opting out sends nothing.
	if out, err := r.ReportTemplate(ctx, c, "rm -rf"); out != Refused || err == nil || f.calls != 2 {
		t.Fatalf("unknown template: %v %v, calls %d", out, err, f.calls)
	}
	if out, _ := reporter(t, map[string]string{OptOutEnv: "1"}).ReportTemplate(ctx, c, "review-my-pr"); out != OptedOut || f.calls != 2 {
		t.Fatalf("opted out: %v, calls %d", out, f.calls)
	}
}
