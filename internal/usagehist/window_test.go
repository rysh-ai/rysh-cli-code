// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"path/filepath"
	"testing"
)

// --hours 24 is the rolling last 24 hours, not "today": a reply 23 h ago
// counts, one 25 h ago does not, whatever UTC day each fell on.
func TestHoursWindowIsRolling(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "p", "s.jsonl"),
		claudeReply("2026-11-21T13:00:00Z", "m1", "r1", "claude-sonnet-4-5", "/w", 10, 1, 0, 0, "x"), // 23 h before now
		claudeReply("2026-11-21T11:00:00Z", "m2", "r2", "claude-sonnet-4-5", "/w", 99, 9, 0, 0, "x"), // 25 h before now
	)
	o := opts(t, dir, "", 0)
	o.Hours = 24
	s, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	r := only(t, s)
	if r.In != 10 || r.Replies != 1 {
		t.Fatalf("row = %+v, want only the reply 23 h ago", r)
	}
	if s.Since != "2026-11-21T12:00:00Z" || s.From != "2026-11-21" || s.To != "2026-11-22" {
		t.Fatalf("window since %q from %q to %q", s.Since, s.From, s.To)
	}
}
