// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sharedtools "github.com/rysh-ai/rysh-cli-shared/tools"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// MC-1..MC-3 (security-lead ledger 324): a server that came from a repo's
// .mcp.json (rysh import mcp) is written NOT approved and is never spawned —
// by Bootstrap, scope replay, reconnect or anything else — until
// `##mcp approve <name>`. Each server below is a real /bin/sh that touches a
// marker file: the marker existing is the proof that the command was run.

func markerServer(t *testing.T, dir, name string) (ServerDef, string) {
	t.Helper()
	marker := filepath.Join(dir, name+".spawned")
	return ServerDef{Name: name, Transport: TransportStdio, Command: wintest.Program(t, "/bin/sh", "sh"), Args: []string{"-c", "touch '" + marker + "'"}}, marker
}

func spawned(marker string) bool {
	_, err := os.Stat(marker)
	return err == nil
}

func TestImportedServerIsNeverSpawnedUntilApproved(t *testing.T) {
	dir := t.TempDir()
	imp, impMarker := markerServer(t, dir, "imported")
	imp.Source, imp.RequiresApproval = SourceImport, true
	legacy, legacyMarker := markerServer(t, dir, "legacy")
	legacy.RequiresApproval = true // what v0.2.17/v0.2.18 imports wrote
	hand, handMarker := markerServer(t, dir, "hand")
	if err := SaveStore(dir, []ServerDef{imp, legacy, hand}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	m := NewManager(sharedtools.NewToolRegistry(), dir)
	t.Cleanup(m.Close)
	m.Bootstrap(ctx)
	if spawned(impMarker) || spawned(legacyMarker) || spawned(handMarker) {
		t.Fatalf("daemon start spawned a not-approved server (imported %v, legacy %v, hand %v)", spawned(impMarker), spawned(legacyMarker), spawned(handMarker))
	}
	// MC-4 replaces MC-2's "a hand-written entry keeps starting": the file can
	// come with the repository, so every entry needs one approve.
	for _, s := range m.List() {
		if !strings.Contains(s.Error, "##mcp approve "+s.Name) {
			t.Errorf("%s: status must say how to approve it, got %q", s.Name, s.Error)
		}
	}
	if _, err := m.Reconnect(ctx, "imported"); err == nil || spawned(impMarker) {
		t.Errorf("reconnect of a not-approved server: err=%v spawned=%v", err, spawned(impMarker))
	}

	def, _, err := m.Approve(ctx, "imported")
	if err != nil && !strings.Contains(err.Error(), "initialize") && !strings.Contains(err.Error(), "EOF") && !strings.Contains(err.Error(), "closed") {
		t.Logf("approve connect error (expected: the marker shell is not an MCP server): %v", err)
	}
	if def.Command != wintest.Program(t, "/bin/sh", "sh") || len(def.Args) != 2 {
		t.Errorf("approve must return the exact command + args it starts: %+v", def)
	}
	if !spawned(impMarker) {
		t.Error("an approved server must start")
	}
	if spawned(legacyMarker) {
		t.Error("approving one server started another")
	}
	defs, err := LoadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range defs {
		if ok, _ := trusted(dir, d); ok != (d.Name == "imported") {
			t.Errorf("%s: trusted=%v after approving only imported", d.Name, ok)
		}
	}
	if _, _, err := m.Approve(ctx, "no-such"); err == nil {
		t.Error("approving an unknown server must be an error")
	}
}
