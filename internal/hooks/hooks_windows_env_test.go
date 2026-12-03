// SPDX-License-Identifier: Apache-2.0

package hooks

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Windows environment names are case-insensitive and come as "Path",
// "SystemRoot": the allow-list must match them on Windows (a hook there got
// no PATH at all, G10), and hand them on under the listed name. On unix the
// match stays exact.
func TestHookEnvironMatchesWindowsNamesWhateverTheirCase(t *testing.T) {
	in := []string{"Path=C:\\bin", "Home=C:\\h", "lc_all=C", "Secret_Token=x", "GH_TOKEN=x"}
	envNamesFold(t, true)
	got := hookEnviron(in)
	want := []string{"PATH=C:\\bin", "HOME=C:\\h", "LC_ALL=C"}
	if !slices.Equal(got, want) {
		t.Fatalf("windows: %q, want %q", got, want)
	}
	envNamesFold(t, false)
	if got := hookEnviron(in); len(got) != 0 {
		t.Fatalf("unix: %q, want nothing (names are exact there)", got)
	}
}

func envNamesFold(t *testing.T, on bool) {
	t.Helper()
	old := envNamesFoldCase
	envNamesFoldCase = on
	t.Cleanup(func() { envNamesFoldCase = old })
}

// bashPath is p as a bash command line takes it on this host: Git for
// Windows' bash reads C:/x, while C:\x loses its backslashes (G10).
func bashPath(p string) string { return filepath.ToSlash(p) }

// msysPath is how Git for Windows' bash shows p in $PWD (C:\a\b is /c/a/b);
// p itself elsewhere.
func msysPath(p string) string {
	if len(p) >= 2 && p[1] == ':' {
		return "/" + strings.ToLower(p[:1]) + filepath.ToSlash(p[2:])
	}
	return p
}
