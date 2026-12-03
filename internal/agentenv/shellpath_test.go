// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"strings"
	"testing"
)

// withShellSeparator runs the rest of the test as if on a host whose path
// separator is sep: '\\' is the Windows form, checkable on any host.
func withShellSeparator(t *testing.T, sep rune) {
	t.Helper()
	old := SetShellSeparatorForTest(sep)
	t.Cleanup(func() { SetShellSeparatorForTest(old) })
}

func withBinary(t *testing.T, p string) {
	t.Helper()
	old := Binary()
	SetBinaryForTest(p)
	t.Cleanup(func() { SetBinaryForTest(old) })
}

// WIN-P (G10 Windows run): a pane's shell on Windows is Git bash or dash, and
// the rysh path in the typed line came out as 'C:'\\'g10'\\'x.test.exe' -
// backslash runs that bash and dash did not survive (`test: too many
// arguments`, `unexpected operator`). Every path in a POSIX shell line is
// written with forward slashes, which both accept as C:/g10/x.test.exe.
func TestShellSlashesConvertsOnlyTheHostSeparator(t *testing.T) {
	withShellSeparator(t, '\\')
	if got, want := ShellSlashes(`C:\g10\x.test.exe`), "C:/g10/x.test.exe"; got != want {
		t.Errorf("windows: ShellSlashes = %q, want %q", got, want)
	}
	withShellSeparator(t, '/')
	// On unix a backslash is an ordinary name character and must stay one.
	if got, want := ShellSlashes(`/a\b/c`), `/a\b/c`; got != want {
		t.Errorf("unix: ShellSlashes = %q, want %q (unchanged)", got, want)
	}
}

func TestTheTypedLineNamesTheBinaryWithForwardSlashesOnWindows(t *testing.T) {
	withShellSeparator(t, '\\')
	withBinary(t, `C:\g10\x.test.exe`)
	line := TypedLineUnless(Claude, `test "$PWD" != 'C:/w'`, "claude")
	want := "test -x 'C:/g10/x.test.exe' && 'C:/g10/x.test.exe' exec-clean --agent claude"
	if !strings.HasPrefix(line, want) {
		t.Errorf("line:\n  %s\nwant prefix\n  %s", line, want)
	}
	if strings.Contains(line, `'\\'`) {
		t.Errorf("a backslash run is left in the line: %s", line)
	}
}

func TestTheSandboxedLineWritesEveryPathWithForwardSlashesOnWindows(t *testing.T) {
	withShellSeparator(t, '\\')
	withBinary(t, `C:\g10\rysh.exe`)
	line := SandboxedTypedLine(Claude, "box", `C:\w\.rysh`, `C:\w`, "claude", `C:\bus`)
	for _, want := range []string{
		"test -x 'C:/g10/rysh.exe' && 'C:/g10/rysh.exe' exec-clean --agent claude",
		"--rysh-dir 'C:/w/.rysh' --workspace 'C:/w' --bus-data-dir 'C:/bus' -- claude",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("line:\n  %s\nwant\n  %s", line, want)
		}
	}
	if strings.Contains(line, `'\\'`) {
		t.Errorf("a backslash run is left in the line: %s", line)
	}
}

// On unix the lines are byte-identical to before: a literal backslash in a
// name keeps its any-shell spelling.
func TestTheTypedLineIsUnchangedOnUnix(t *testing.T) {
	withShellSeparator(t, '/')
	withBinary(t, `/opt/a\b/rysh`)
	line := TypedLine(Claude, "claude")
	if !strings.HasPrefix(line, `test -x '/opt/a'\\'b/rysh' && `) {
		t.Errorf("unix line changed: %s", line)
	}
}
