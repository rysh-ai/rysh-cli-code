// SPDX-License-Identifier: Apache-2.0

package review

import (
	"strings"
	"testing"
)

// Design 139 r4 (row 15847 LOW-2): an issue or PR reference in a finding
// links and notifies like a mention does; it is posted as code.
func TestFindingBodiesNeutralizeIssueRefs(t *testing.T) {
	body := "see #123, acme/tools#45 and GH-9; keep a#b, x#1y, #define and C# as they are"
	p := PlanReview(Findings{Summary: body, Comments: []ReviewComment{{Path: "a.go", Line: 2, Side: "RIGHT", Body: body}}}, planFiles)
	if len(p.Comments) != 1 {
		t.Fatalf("comment dropped: %+v", p)
	}
	for what, s := range map[string]string{"comment": p.Comments[0].Body, "review body": p.Body} {
		for _, want := range []string{"`#123`", "`acme/tools#45`", "`GH-9`", "a#b", "x#1y", "#define", "C#"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s lacks %q:\n%s", what, want, s)
			}
		}
		for _, bad := range []string{"see #123", " acme/tools#45", " GH-9"} {
			if strings.Contains(s, bad) {
				t.Errorf("%s keeps the live ref %q:\n%s", what, bad, s)
			}
		}
	}
}
