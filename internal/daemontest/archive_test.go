// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
)

// ARCH (0.2.22) end to end: a pane is archived (hidden from the pane list,
// kept with its meta, listed by ##pane archived) and restored by
// ##pane unarchive; nothing about it is deleted.
func TestPaneArchiveThroughTheDaemon(t *testing.T) {
	s := daemontest.Fresh(t)
	s.MustSucceed(t, "##new pane")
	ids := paneIDs(t, s)
	if len(ids) < 2 {
		t.Fatalf("want two panes, got %v", ids)
	}
	keep, arch := ids[0], ids[1]
	s.MustSucceed(t, "##pane meta --pane "+arch+" set claude.session_id 0f0f0f0f-4444-4555-8666-777777777777")

	out := s.MustSucceed(t, "##pane archive --pane "+arch+" --json")
	var res struct {
		ID         string `json:"id"`
		Archived   bool   `json:"archived"`
		ArchivedAt string `json:"archived_at"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &res); err != nil || res.ID != arch || !res.Archived || res.ArchivedAt == "" {
		t.Fatalf("##pane archive --json = %+v (%v)\n%s", res, err, out)
	}
	if got := paneIDs(t, s); contains(got, arch) || !contains(got, keep) {
		t.Fatalf("##pane list after archive = %v (archived %s must be hidden)", got, arch)
	}
	listed := s.MustSucceed(t, "##pane archived --json")
	var al struct {
		Panes []struct {
			ID         string `json:"id"`
			ArchivedAt string `json:"archived_at"`
		} `json:"panes"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(listed)), &al); err != nil || len(al.Panes) != 1 || al.Panes[0].ID != arch {
		t.Fatalf("##pane archived --json = %+v (%v)\n%s", al, err, listed)
	}
	// Kept: the meta that lets its agent resume is still on the pane.
	if m := s.MustSucceed(t, "##pane meta --pane "+arch); !strings.Contains(m, "0f0f0f0f-4444-4555-8666-777777777777") {
		t.Fatalf("archive dropped the pane meta:\n%s", m)
	}
	// Archiving twice is a report, not a second change.
	s.MustFail(t, "##pane archive --pane "+arch)

	s.MustSucceed(t, "##pane unarchive --pane "+arch)
	if got := paneIDs(t, s); !contains(got, arch) {
		t.Fatalf("##pane list after unarchive = %v", got)
	}
	if listed := s.MustSucceed(t, "##pane archived --json"); strings.Contains(listed, arch) {
		t.Fatalf("still listed as archived:\n%s", listed)
	}
	if m := s.MustSucceed(t, "##pane meta --pane "+arch); strings.Contains(m, "pane.archived") {
		t.Fatalf("unarchive left the archived mark:\n%s", m)
	}
	s.MustFail(t, "##pane unarchive --pane "+arch)
	s.MustFail(t, "##pane archive --pane no-such-pane")

	// The CLI reaches the same verbs: rysh --pane --pane-id <id> archive.
	if out, code := s.CLI(t, "--pane", "--session", s.Name, "--pane-id", arch, "archive", "--json"); code != 0 || !strings.Contains(out, `"archived":true`) {
		t.Fatalf("rysh --pane archive: rc %d\n%s", code, out)
	}
	if got := paneIDs(t, s); contains(got, arch) {
		t.Fatalf("CLI archive did not hide %s: %v", arch, got)
	}
	if out, code := s.CLI(t, "--pane", "--session", s.Name, "--pane-id", arch, "unarchive"); code != 0 {
		t.Fatalf("rysh --pane unarchive: rc %d\n%s", code, out)
	}
}

func contains(ids []string, id string) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}
