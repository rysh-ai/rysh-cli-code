// SPDX-License-Identifier: Apache-2.0

package review

import (
	"strings"
	"testing"
)

// Design 139 r7 (security-lead-rysh-code row 15864 LOW-6): a fence indented
// under a list item belongs to that item, and its first unindented line ends
// both, so what follows renders as a top-level paragraph. Skipping only
// column-0 fences is not enough either: a top-level fence may be indented up
// to three spaces and closed at column 0, and a scanner that reads that closer
// as an opener leaves the paragraph after it live. Knowing which fence GitHub
// sees takes a full list and container parse, so nothing is skipped: names
// inside a code block are wrapped too, which shows backticks there and pings
// no one (a suggestion fence is already plain text). liveLinks reads a fence
// line as a code span, so each name is checked as wrapped instead.
func TestNamesInAndAroundFencesAreWrapped(t *testing.T) {
	for in, names := range map[string][]string{
		"- item\n  ```\n@bob and #12\n```\n":                                           {"@bob", "#12"},
		"1. item\n   ```\n@bob see https://github.com/acme/widgets/issues/7\n   ```\n": {"@bob", "https://github.com/acme/widgets/issues/7"},
		"* item\n   ~~~\n@bob\n~~~\n":                                                  {"@bob"},
		"text\n ```\ncode\n```\nafter @carol\n":                                        {"@carol"},
		"- item\n  ```\n@bob\n  ```\nx\n```\n@carol\n":                                 {"@bob", "@carol"},
		"look:\n```go\n@Override // see #12\n```\nthen @bob\n~~~\n@carol\n~~~":         {"@Override", "#12", "@bob", "@carol"},
	} {
		out := plainText(in)
		for _, name := range names {
			if !strings.Contains(out, "`"+name+"`") {
				t.Errorf("plainText(%q) = %q leaves %s unwrapped", in, out, name)
			}
		}
		// The wrap never makes a line that opens or closes a fence.
		if strings.Count(out, "\n```\n")+strings.Count(out, "\n   ```\n") != strings.Count(in, "\n```\n")+strings.Count(in, "\n   ```\n") {
			t.Errorf("plainText(%q) = %q changed the fence lines", in, out)
		}
	}
}
