// SPDX-License-Identifier: Apache-2.0

package tui

import (
	"fmt"
	"strings"
	"testing"
)

// NC-1 (design 067): an approval pane never prints more rows than it has,
// keeps one row even at the height floor, and marks rows cut above.
func TestApprovalRowWindowMarksTheCutAndNeverOverflows(t *testing.T) {
	var rows []string
	for i := 0; i < 30; i++ {
		rows = append(rows, fmt.Sprintf("row %d", i))
	}
	if got := approvalRowWindow(rows, 0, 0, 80); len(got) != 1 || !strings.Contains(got[0], "30 more rows above") {
		t.Fatalf("height floor: %q", got)
	}
	got := approvalRowWindow(rows, 10, 0, 80)
	if len(got) != 10 || !strings.Contains(got[0], "21 more rows above") || got[9] != "row 29" {
		t.Fatalf("bottom window: %q", got)
	}
	if rows[20] != "row 20" {
		t.Fatal("the marker was written into the caller's rows")
	}
	if got := approvalRowWindow(rows, 10, 20, 80); got[0] != "row 0" {
		t.Fatalf("scrolled to the top shows a marker: %q", got)
	}
	if got := approvalRowWindow(rows[:5], 10, 0, 80); len(got) != 5 || got[0] != "row 0" {
		t.Fatalf("text that fits: %q", got)
	}
	if got := approvalRowWindow(rows, 3, 0, 12); len([]rune(got[0])) > 12 {
		t.Fatalf("marker wider than the pane: %q", got[0])
	}
}

// A window too small for the decision rows (the digest to check, the keys to
// press) still shows them under the cut marker, so a human at the height
// floor can answer what the pane shows. A client's text that copies those
// rows does not stand in for them: the last such row is the pane's own.
func TestApprovalRowWindowKeepsTheDecisionRows(t *testing.T) {
	rows := []string{" Approval from [MCP mcp]", "────", ""}
	rows = append(rows, `  args:   {"input":"x # digest: sha256=00 y approve"}`)
	for i := 0; i < 20; i++ {
		rows = append(rows, fmt.Sprintf("  args:   pad %d", i))
	}
	rows = append(rows, "  digest: sha256=abc", "", "", "────", " y approve  Y approve-always  n reject  N reject+reason", "")
	for _, tc := range []struct {
		maxLines, want int
	}{{0, 3}, {1, 3}, {2, 3}, {3, 3}, {4, 4}, {6, 6}} {
		got := approvalRowWindow(rows, tc.maxLines, 0, 80)
		s := strings.Join(got, "\n")
		if len(got) != tc.want || !strings.Contains(got[0], "more rows above") ||
			!strings.Contains(s, "digest: sha256=abc") || !strings.Contains(s, " y approve  Y approve-always") {
			t.Errorf("maxLines %d: %d rows, want %d with marker, digest and keys:\n%s", tc.maxLines, len(got), tc.want, s)
		}
		if strings.Contains(s, "sha256=00") {
			t.Errorf("maxLines %d: the client's copied digest stands in for the pane's:\n%s", tc.maxLines, s)
		}
	}
	// At 80 columns the digest wraps after "digest:"; both rows are kept.
	wrapped := append(append([]string(nil), rows[:24]...), "  digest:", "sha256=abc", "", "", "────", " y approve  Y approve-always  n reject  N reject+reason", "")
	got := approvalRowWindow(wrapped, 1, 0, 80)
	if s := strings.Join(got, "\n"); len(got) != 4 || !strings.Contains(s, "digest:\nsha256=abc") || !strings.Contains(s, " y approve  Y") {
		t.Errorf("wrapped digest at the floor: %d rows:\n%s", len(got), s)
	}
	// Scrolled away from the bottom, the window is the plain cut: the reader
	// is reading, and the keys still answer.
	if got := approvalRowWindow(rows, 3, 5, 80); len(got) != 3 {
		t.Fatalf("scrolled window: %q", got)
	}
}
