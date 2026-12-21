// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"path/filepath"
	"testing"
)

// TEAM-MEM (design 010 §3b): memory.team is opt-in per project, strictest wins
// against the org file, and every memory-off reason turns it off too.

func teamProject(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestMemoryTeamOffByDefaultAndStrictestWins(t *testing.T) {
	if Load(t.TempDir()).MemoryRules().Team {
		t.Fatal("team memory is on with no policy file")
	}
	if Load(teamProject(t, "memory:\n  enabled: true\n")).MemoryRules().Team {
		t.Fatal("team memory is on without memory.team: true")
	}
	on := teamProject(t, "memory:\n  team: true\n")
	if !Load(on).MemoryRules().Team {
		t.Fatal("memory.team: true did not turn it on")
	}
	for name, org := range map[string]string{
		"org team off":    "memory:\n  team: false\n",
		"org memory off":  "memory:\n  enabled: false\n",
		"managed privacy": "managed:\n  privacy:\n    memory: \"off\"\n",
	} {
		if Merge(LoadOrg(orgFile(t, org)), Load(on)).MemoryRules().Team {
			t.Errorf("%s: team memory stayed on", name)
		}
	}
	if Load(teamProject(t, "memory:\n  team: true\n  enabled: false\n")).MemoryRules().Team {
		t.Error("memory.enabled: false left team memory on")
	}
	if Load(teamProject(t, "memory:\n  team: [true]\n")).MemoryRules().Team {
		t.Error("a policy that failed to load left team memory on")
	}
}
