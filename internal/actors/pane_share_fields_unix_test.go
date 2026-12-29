// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package actors

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SH-1 C2d: an agent typed into the shell (no launch record) is read from its
// own argv; a claude started with no permission flag is default.
func TestLiveSnapshotReadsThePermissionModeOfATypedAgentFromItsArgv(t *testing.T) {
	const version = "9.9.997"
	root := keptFixtureDir(t)
	versions := filepath.Join(root, ".local", "share", "claude", "versions")
	if err := os.MkdirAll(versions, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	pid := startProgramAs(t, filepath.Join(versions, version), filepath.Join(root, "claude"), "claude", version)
	t.Setenv("HOME", root)

	nc := startInProcessNATS(t)
	p := &PaneActor{id: "perm-argv-pane", pub: msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())}
	p.syncForegroundProgram(pid)
	if got := p.Program(); got != "claude" {
		t.Fatalf("precondition: Program() = %q, want claude", got)
	}
	if got, ok := snapKey(t, p.buildSnapshot(false, false, false), "permission_mode"); !ok || got != "default" {
		t.Fatalf("typed claude with no permission flag: permission_mode = %q (present %v), want default", got, ok)
	}
}
