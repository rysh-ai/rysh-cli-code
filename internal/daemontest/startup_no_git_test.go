// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
)

// CC1-F1 (qa CC1-S finding F-1, out/qa-cc1/cc1s-verdict.md): on a clean Mac
// /usr/bin/git is a stub that pops the Command Line Developer Tools installer,
// and the desktop app's bundled daemon ran it four times at its first launch,
// before any workspace needed git. A daemon start in a plain (non-git)
// directory runs no git at all; git is for when the user opens a repo.
func TestDaemonStartupRunsNoGit(t *testing.T) {
	bin := daemontest.Binary(t) // built first: the build may use git itself
	fake := t.TempDir()
	log := filepath.Join(fake, "git-calls.log")
	// Logs, then runs the real git, so the daemon behaves as it would; the
	// test is about whether it is called at all.
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + log + "'\nexec /usr/bin/git \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fake, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	s := daemontest.FreshWithBinary(t, bin)
	s.WaitReady(t)
	time.Sleep(5 * time.Second) // startup work that runs after the first answer
	b, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if calls := strings.TrimSpace(string(b)); calls != "" {
		t.Fatalf("the daemon ran git at startup in a non-git directory (each pops the developer-tools installer on a clean Mac):\n%s", calls)
	}
}
