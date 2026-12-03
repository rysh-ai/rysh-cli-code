// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// hm-order-010 M4: `rysh mates` is the command; `heymates` and `family` stay
// working aliases (the hosted runner still execs `rysh_local family
// apply|serve` from a digest-pinned image).
func TestMatesCommandWithHeymatesAndFamilyAliases(t *testing.T) {
	wintest.NeedSourceTree(t) // reads repository files
	names := map[string]bool{}
	for _, n := range dispatchedCommands(t) {
		names[n] = true
	}
	for _, name := range []string{"mates", "heymates", "family"} {
		if !ptylessCommands[name] {
			t.Errorf("%q is not in the PTY-free command list", name)
		}
		if !names[name] {
			t.Errorf("run() does not dispatch %q", name)
		}
	}
	for name, usage := range map[string]string{"usage": familyUsage, "serve": familyServeUsage, "apply": familyApplyUsage} {
		// The one line that names the older aliases is the exception.
		var kept []string
		for _, l := range strings.Split(usage, "\n") {
			if !strings.Contains(l, "are older names for the same command") {
				kept = append(kept, l)
			}
		}
		usage = strings.Join(kept, "\n")
		if !strings.Contains(usage, "rysh mates ") || strings.Contains(usage, "rysh heymates ") || strings.Contains(usage, "rysh family ") {
			t.Errorf("%s must name rysh mates only:\n%s", name, usage)
		}
		if strings.Contains(strings.ToLower(usage), "famil") {
			t.Errorf("%s still says family:\n%s", name, usage)
		}
	}
}

// The top-level help names `rysh mates` and says family only as the old name.
func TestTopLevelHelpNamesMates(t *testing.T) {
	// captureStdout drains the pipe while printUsage writes: the help is larger
	// than a Windows pipe buffer, and writing it all first hung there (G10).
	out := captureStdout(t, printUsage)
	var block []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "mates") || strings.Contains(strings.ToLower(l), "famil") {
			block = append(block, l)
		}
	}
	text := strings.Join(block, "\n")
	if !strings.Contains(text, "rysh mates ls") || !strings.Contains(text, "rysh mates chat") || !strings.Contains(text, "/api/mates") {
		t.Errorf("help lacks rysh mates:\n%s", text)
	}
	for _, l := range block {
		low := strings.ToLower(l)
		if strings.Contains(low, "famil") && !strings.Contains(l, "`rysh family …` and `rysh heymates …` are older names") {
			t.Errorf("help line says family: %q", l)
		}
	}
}
