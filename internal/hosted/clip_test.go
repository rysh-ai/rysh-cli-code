// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// cli-core review 11-12 (boat-web BG S4 follow-up): clip() strips every control character
// (C0, DEL and C1 such as U+009B, a CSI on some terminals) and never splits a UTF-8 rune.

func TestClipStripsAllControls(t *testing.T) {
	for _, c := range []string{"\x1b", "\x7f", "\u009b", "\u0085", "\t", "\n"} {
		got := clip("a"+c+"b", 200)
		if got != "a b" {
			t.Errorf("%q: got %q, want %q", c, got, "a b")
		}
	}
}

func TestClipCutsOnARuneBoundary(t *testing.T) {
	s := strings.Repeat("é", 150) // 2 bytes each
	for _, n := range []int{1, 199, 200, 201} {
		got := clip(s, n)
		if !utf8.ValidString(got) || len(got) > n {
			t.Errorf("n=%d: %d bytes, valid=%v", n, len(got), utf8.ValidString(got))
		}
	}
	if got := clip("héllo", 200); got != "héllo" {
		t.Errorf("short text changed: %q", got)
	}
}
