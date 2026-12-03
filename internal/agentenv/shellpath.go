// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"path/filepath"
	"strings"
)

// shellSeparator is this host's path separator as ShellSlashes sees it. A seam
// (SetShellSeparatorForTest), so the Windows form of every typed line can be
// checked on any host.
var shellSeparator = filepath.Separator

// ShellSlashes writes a host path the way a pane's POSIX shell must read it:
// with '/' for this host's separator (WIN-P). A pane shell is sh, bash, zsh,
// dash or fish — on Windows, Git bash or dash — and a Windows path written
// with '\' reaches it as backslash runs ('C:'\\'x', the any-shell quoting of
// a '\'), which a G10 Windows run showed bash (`test: too many arguments`) and
// dash (`unexpected operator`) do not survive. Git bash and dash both take
// C:/x/y, and so does rysh exec-clean (Go on Windows accepts '/'). On unix the
// separator is already '/', so it returns p unchanged: a '\' there is a name
// character and keeps its quoting.
func ShellSlashes(p string) string {
	if shellSeparator == '/' {
		return p
	}
	return strings.ReplaceAll(p, string(shellSeparator), "/")
}

// SetShellSeparatorForTest pins the separator ShellSlashes converts (tests
// only) and returns the previous one, for the test to restore.
func SetShellSeparatorForTest(sep rune) rune {
	old := shellSeparator
	shellSeparator = sep
	return old
}
