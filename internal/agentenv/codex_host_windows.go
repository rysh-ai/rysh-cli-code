// SPDX-License-Identifier: Apache-2.0

//go:build windows

package agentenv

import (
	"fmt"
	"io"
)

// CodexHostMain on Windows runs plain codex: there is no unix socket lease to
// pass across an exec, so messages reach codex on its next turn.
func CodexHostMain(args, environ []string, stderr io.Writer, execFn ExecFunc) int {
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	if len(args) < 2 {
		fmt.Fprintln(stderr, "usage: rysh codex-host --handoff <file> -- codex [args…]")
		return 2
	}
	args = args[1:]
	path, err := lookPath(args[0], environ)
	if err != nil {
		fmt.Fprintf(stderr, "codex-host: %v\n", err)
		return 127
	}
	fmt.Fprintln(stderr, "rysh: mid-turn delivery is off for this codex (not supported on Windows)")
	if err := execFn(path, args, environ); err != nil {
		fmt.Fprintf(stderr, "codex-host: exec %s: %v\n", args[0], err)
		return 126
	}
	return 0
}
