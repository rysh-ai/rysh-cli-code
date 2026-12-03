// SPDX-License-Identifier: Apache-2.0

package channels

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// WT-3: a signal sidecar_cmd comes from a project file; in an untrusted
// workspace it is never executed.
func TestWT3UntrustedSignalSidecarNotSpawned(t *testing.T) {
	SetWorkspaceUntrusted(true)
	t.Cleanup(func() { SetWorkspaceUntrusted(false) })
	marker := filepath.Join(t.TempDir(), "spawned")
	a := NewSignalAdapter(msg.ChannelConfig{Number: "+10000000000", SidecarAddr: filepath.Join(t.TempDir(), "none.sock"),
		SidecarCmd: "/usr/bin/touch " + marker})
	err := a.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "##workspace trust") {
		t.Fatalf("want a refusal naming ##workspace trust, got %v", err)
	}
	if _, serr := os.Stat(marker); serr == nil {
		t.Fatal("the sidecar command ran in an untrusted workspace")
	}
}

// WT-6: trust is re-checked when a project-named command is about to run, not
// only at daemon start: an edit after trust (a git pull) is refused at the
// next plugin or sidecar start.
func TestWT6TrustRecheckedAtStart(t *testing.T) {
	trusted := true
	SetTrustCheck(func() (bool, string) {
		if trusted {
			return true, ""
		}
		return false, "its definition changed since it was approved"
	})
	t.Cleanup(func() { SetTrustCheck(nil) })
	if WorkspaceUntrusted() {
		t.Fatal("trusted workspace reported untrusted")
	}
	trusted = false // a pull edits a SKILL.md / plugin manifest
	marker := filepath.Join(t.TempDir(), "spawned")
	a := NewSignalAdapter(msg.ChannelConfig{Number: "+10000000000", SidecarAddr: filepath.Join(t.TempDir(), "none.sock"),
		SidecarCmd: "/usr/bin/touch " + marker})
	if err := a.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "##workspace trust") {
		t.Fatalf("want a refusal after the edit, got %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the sidecar ran after an edit to a trusted workspace")
	}
}
