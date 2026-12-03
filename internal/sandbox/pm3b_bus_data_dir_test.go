// SPDX-License-Identifier: Apache-2.0

package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// PM-3b (design 101, security-lead ledger 348): the session's JetStream store
// holds the pane snapshots, durable meta and usage aggregates. By default it is
// <RyshDir>/nats and the rysh-dir deny covers it; a configured nats.data_dir
// elsewhere (e.g. inside the project) must be hidden the same way, or a
// sandboxed agent could read or rewrite the store on disk.

func busDataLayout(t *testing.T) (layout, string) {
	t.Helper()
	l := newLayout(t)
	data := filepath.Join(l.ws, "natsdata")
	if err := os.MkdirAll(filepath.Join(data, "jetstream"), 0o700); err != nil {
		t.Fatal(err)
	}
	return l, data
}

func TestPM3bMacOSDeniesABusDataDirOutsideTheRyshDir(t *testing.T) {
	needMacOSPlan(t)
	l, data := busDataLayout(t)
	agent := installAgent(t, filepath.Join(l.root, "opt", "bin"))
	plan, err := macPlan(t, l, agent, func(_ *Profile, s *Spec) { s.BusDataDirs = []string{data} })
	if err != nil {
		t.Fatal(err)
	}
	want := `(deny file-read* file-read-data file-write* (subpath "` + data + `"))`
	if !strings.Contains(plan.SBPL, want) {
		t.Fatalf("profile does not deny the bus data dir %s:\n%s", data, plan.SBPL)
	}
	// The deny must come after the workspace allow it overrides (last match wins).
	if strings.Index(plan.SBPL, want) < strings.Index(plan.SBPL, `(allow file-write* (subpath "`+l.ws+`")`) {
		t.Fatal("the bus data dir deny comes before the workspace allow, so the allow wins")
	}
}

func TestPM3bBwrapHidesABusDataDirInsideTheWorkspace(t *testing.T) {
	l, data := busDataLayout(t)
	plan, err := bwrapPlan(t, l, func(p *Profile, s *Spec) { p.Network = false; s.BusDataDirs = []string{data} })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan.Argv, "\x00"), "--tmpfs\x00"+data) {
		t.Fatalf("bwrap does not hide the bus data dir %s: %q", data, plan.Argv)
	}
}

func TestPM3bWorkspaceInsideTheBusDataDirIsRefused(t *testing.T) {
	l, data := busDataLayout(t)
	s := l.spec(Profile{Name: "default"})
	s.Workspace = filepath.Join(data, "jetstream")
	s.BusDataDirs = []string{data}
	if err := CheckSpec(s); err == nil || !strings.Contains(err.Error(), "bus data") {
		t.Fatalf("a workspace inside the bus data dir must be refused, got %v", err)
	}
}

// The default (inside the rysh dir) needs nothing new: the rysh-dir deny
// already covers it, and an empty BusDataDir changes nothing.
func TestPM3bDefaultDataDirAddsNoRule(t *testing.T) {
	needMacOSPlan(t)
	l := newLayout(t)
	agent := installAgent(t, filepath.Join(l.root, "opt", "bin"))
	plain, err := macPlan(t, l, agent, nil)
	if err != nil {
		t.Fatal(err)
	}
	inside, err := macPlan(t, l, agent, func(_ *Profile, s *Spec) { s.BusDataDirs = []string{filepath.Join(l.rysh, "nats")} })
	if err != nil {
		t.Fatal(err)
	}
	if plain.SBPL != inside.SBPL {
		t.Fatalf("a bus data dir inside the rysh dir changed the profile:\n%s\n---\n%s", plain.SBPL, inside.SBPL)
	}
}

// The sandbox learns the store from the daemon's own session records (the
// same files BusPorts reads), never from the agent's env: absolute paths
// only; unreadable or relative entries are skipped (the list only adds
// refusals).
func TestPM3bBusDataDirsFromTheSessionRecords(t *testing.T) {
	l := newLayout(t)
	data := filepath.Join(l.root, "elsewhere", "nats")
	q, _ := json.Marshal(data) // a Windows path's \ must be escaped in JSON
	writeFile(t, filepath.Join(l.rysh, "sessions", "a.json"), `{"name":"a","nats_port":4300,"nats_data_dir":`+string(q)+`}`)
	writeFile(t, filepath.Join(l.rysh, "sessions", "b.json"), `{"name":"b","nats_port":4301,"nats_data_dir":"relative/nats"}`)
	writeFile(t, filepath.Join(l.rysh, "sessions", "c.json"), `not json`)
	writeFile(t, filepath.Join(l.rysh, "sessions", "d.json"), `{"name":"d","nats_port":4302}`)
	got := BusDataDirs(l.rysh)
	if len(got) != 1 || got[0] != data {
		t.Fatalf("BusDataDirs = %q, want [%s]", got, data)
	}
	if BusDataDirs("") != nil {
		t.Fatal("no rysh dir must give no dirs")
	}
}

// A store outside the workspace but under a path the profile mounts read-only
// is still hidden: "visible" is every mounted area, not only the workspace.
func TestPM3bBwrapHidesAStoreUnderAReadOnlyMount(t *testing.T) {
	l := newLayout(t)
	shared := filepath.Join(l.root, "shared")
	data := filepath.Join(shared, "nats")
	if err := os.MkdirAll(filepath.Join(data, "jetstream"), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, err := bwrapPlan(t, l, func(p *Profile, s *Spec) {
		p.Network = false
		p.ReadOnly = append(p.ReadOnly, shared)
		s.BusDataDirs = []string{data}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan.Argv, "\x00"), "--tmpfs\x00"+data) {
		t.Fatalf("a store under a read-only mount is visible: %q", plan.Argv)
	}
}

// channels' read (1): the sandbox home is allowed read+write AFTER the state
// dirs' deny, and stateDirs drops a store inside RyshDir (where the home
// lives), so a store inside the sandbox home would be open. Refuse it.
func TestPM3bStoreInsideTheSandboxHomeIsRefused(t *testing.T) {
	l := newLayout(t)
	s := l.spec(Profile{Name: "default"})
	if err := os.MkdirAll(s.Home, 0o700); err != nil {
		t.Fatal(err)
	}
	s.BusDataDirs = []string{filepath.Join(s.Home, "nats")}
	if err := CheckSpec(s); err == nil || !strings.Contains(err.Error(), "bus data") {
		t.Fatalf("a store inside the sandbox home must be refused, got %v", err)
	}
}
