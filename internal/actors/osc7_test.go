// SPDX-License-Identifier: Apache-2.0

package actors

// Phase 4 (bash-shell-mode): OSC 7 cwd scanner tests.

import (
	"runtime"
	"testing"
)

// osc7Native is the path the scanner reports for a POSIX file-URL path: on
// Windows normalizeOSC7Path makes it native (G10: the tests named the POSIX form).
func osc7Native(p string) string { return normalizeOSC7Path(p, runtime.GOOS == "windows") }

func TestOSC7SingleChunk(t *testing.T) {
	var s osc7Scanner
	path, ok := s.feed([]byte("noise\x1b]7;file://host/Users/me/proj\x07more"))
	if !ok || path != osc7Native("/Users/me/proj") {
		t.Fatalf("got %q ok=%v", path, ok)
	}
}

func TestOSC7STTerminator(t *testing.T) {
	var s osc7Scanner
	path, ok := s.feed([]byte("\x1b]7;file://h/tmp\x1b\\"))
	if !ok || path != osc7Native("/tmp") {
		t.Fatalf("got %q ok=%v", path, ok)
	}
}

func TestOSC7LastWins(t *testing.T) {
	var s osc7Scanner
	path, ok := s.feed([]byte("\x1b]7;file://h/a\x07\x1b]7;file://h/b\x07"))
	if !ok || path != osc7Native("/b") {
		t.Fatalf("got %q ok=%v, want /b", path, ok)
	}
}

func TestOSC7SplitAcrossChunks(t *testing.T) {
	var s osc7Scanner
	if _, ok := s.feed([]byte("out\x1b]7;file://host/Users/me/lon")); ok {
		t.Fatal("incomplete sequence must not report")
	}
	path, ok := s.feed([]byte("g/dir\x07rest"))
	if !ok || path != osc7Native("/Users/me/long/dir") {
		t.Fatalf("got %q ok=%v", path, ok)
	}
}

func TestOSC7SplitInsidePrefix(t *testing.T) {
	var s osc7Scanner
	if _, ok := s.feed([]byte("abc\x1b]7")); ok {
		t.Fatal("prefix fragment must not report")
	}
	path, ok := s.feed([]byte(";file:///x\x07"))
	if !ok || path != osc7Native("/x") {
		t.Fatalf("got %q ok=%v", path, ok)
	}
}

func TestOSC7PercentDecoding(t *testing.T) {
	var s osc7Scanner
	path, ok := s.feed([]byte("\x1b]7;file://h/a%20dir/b\x07"))
	if !ok || path != osc7Native("/a dir/b") {
		t.Fatalf("got %q ok=%v", path, ok)
	}
}

func TestOSC7IgnoresNonFileURL(t *testing.T) {
	var s osc7Scanner
	if _, ok := s.feed([]byte("\x1b]7;http://example.com/x\x07")); ok {
		t.Fatal("non-file URL must be ignored")
	}
	// Other OSC sequences don't confuse the scanner.
	if _, ok := s.feed([]byte("\x1b]0;title\x07plain")); ok {
		t.Fatal("OSC 0 must be ignored")
	}
}

func TestOSC7EmptyHost(t *testing.T) {
	var s osc7Scanner
	path, ok := s.feed([]byte("\x1b]7;file:///var/log\x07"))
	if !ok || path != osc7Native("/var/log") {
		t.Fatalf("got %q ok=%v", path, ok)
	}
}

// On Windows the prompt hooks (conpty.ShellHook) report the drive path after
// the host: PowerShell as /C:/Users/me, cmd.exe's $P as /C:\Users\me. Both
// must come back as a native path; any other OS keeps the path as sent.
func TestOSC7PathNormalisation(t *testing.T) {
	for _, tc := range []struct {
		in      string
		windows bool
		want    string
	}{
		{"/C:/Users/me/proj", true, `C:\Users\me\proj`},
		{`/C:\Users\me`, true, `C:\Users\me`},
		{"/d:/", true, `d:\`},
		{"/d:", true, `d:\`},
		{"//server/share/x", true, `\\server\share\x`},
		{"/Users/me", true, `\Users\me`},
		{"/C:/Users/me", false, "/C:/Users/me"},
		{"/Users/me", false, "/Users/me"},
	} {
		if got := normalizeOSC7Path(tc.in, tc.windows); got != tc.want {
			t.Errorf("normalizeOSC7Path(%q, windows=%v) = %q, want %q", tc.in, tc.windows, got, tc.want)
		}
	}
}
