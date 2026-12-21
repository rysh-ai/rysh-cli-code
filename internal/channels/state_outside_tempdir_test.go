// SPDX-License-Identifier: Apache-2.0

package channels

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// TestMain fails the package when a test leaves channel state in the package
// dir. State paths are relative (.rysh/channel-state/, state.go), so every
// test that writes state must run, and stop its adapters, under t.TempDir; a
// slack cursor that landed here tripped the v0.2.33 clean-worktree gate.
func TestMain(m *testing.M) {
	_, err := os.Stat(".rysh")
	had := err == nil
	code := m.Run()
	if !had {
		if _, err := os.Stat(".rysh"); err == nil {
			var left []string
			_ = filepath.WalkDir(".rysh", func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					left = append(left, p)
				}
				return nil
			})
			fmt.Fprintf(os.Stderr, "--- FAIL: TestMain: channel state written in the package dir, outside t.TempDir: %v\n", left)
			code = 1
		}
	}
	os.Exit(code)
}

// TestChannelStateGuardProbe is the guard's own check: with
// CHSTATE_GUARD_PROBE=1 it saves state from the package dir on purpose, so
// TestMain must fail the package. Skipped otherwise.
func TestChannelStateGuardProbe(t *testing.T) {
	if os.Getenv("CHSTATE_GUARD_PROBE") != "1" {
		t.Skip("set CHSTATE_GUARD_PROBE=1 to check the TestMain guard")
	}
	if err := saveChannelState("guard-probe", "probe", map[string]string{"probe": "guard"}); err != nil {
		t.Fatal(err)
	}
}
