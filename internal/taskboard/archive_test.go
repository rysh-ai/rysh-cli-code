// SPDX-License-Identifier: Apache-2.0

package taskboard

import (
	"strings"
	"testing"
)

// SC-E2 E2-3 (out/surpass-e2-design.md decisions 1 and 6): archive and restore are task fields, not a fifth claim
// state. The holder archives; once a task is done anyone may. Restore follows the same rule.
func TestArchiveAndRestore(t *testing.T) {
	s := openStore(t, testServer(t))
	task, err := s.AddWithRepos("ws", "", "pane:a", []TaskRepo{{Root: "/r/a"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Archive(task.ID, "pane:a", nil); err == nil {
		t.Fatal("an open task nobody holds was archived")
	}
	if _, err := s.Claim(task.ID, "pane:a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Archive(task.ID, "pane:b", nil); err == nil || !strings.Contains(err.Error(), "only its claimant") {
		t.Fatalf("a non-holder archived a claimed task: %v", err)
	}
	gone := []TaskRepo{{Root: "/r/a", Branch: "task/" + task.ID, Base: "origin/main"}}
	got, err := s.Archive(task.ID, "pane:a", gone)
	if err != nil {
		t.Fatal(err)
	}
	if got.ArchivedAt.IsZero() || got.ArchivedBy != "pane:a" || got.State != StateClaimed || got.Repos[0].Worktree != "" {
		t.Fatalf("archived %+v", got)
	}
	if _, err := s.Archive(task.ID, "pane:a", gone); err == nil || !strings.Contains(err.Error(), "already archived") {
		t.Fatalf("archive twice: %v", err)
	}
	if Status(got, false) != StatusArchived {
		t.Fatalf("status %s", Status(got, false))
	}
	back := []TaskRepo{{Root: "/r/a", Branch: "task/" + task.ID, Base: "origin/main", Worktree: "/w/a"}}
	if _, err := s.Restore(task.ID, "pane:b", back); err == nil {
		t.Fatal("a non-holder restored a claimed task")
	}
	got, err = s.Restore(task.ID, "pane:a", back)
	if err != nil || !got.ArchivedAt.IsZero() || got.ArchivedBy != "" || got.Repos[0].Worktree != "/w/a" {
		t.Fatalf("restore %+v %v", got, err)
	}
	if _, err := s.Restore(task.ID, "pane:a", back); err == nil || !strings.Contains(err.Error(), "not archived") {
		t.Fatalf("restore twice: %v", err)
	}
	if _, err := s.Done(task.ID, "pane:a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Archive(task.ID, "pane:b", gone); err != nil {
		t.Fatalf("anyone may archive a done task: %v", err)
	}
}

func TestStatusColumns(t *testing.T) {
	for _, c := range []struct {
		t      Task
		review bool
		want   string
	}{
		{Task{State: StateOpen}, false, StatusBacklog},
		{Task{State: StateOffered}, false, StatusBacklog},
		{Task{State: StateClaimed}, false, StatusInProgress},
		{Task{State: StateClaimed}, true, StatusInReview},
		{Task{State: StateDone}, true, StatusDone},
	} {
		if got := Status(c.t, c.review); got != c.want {
			t.Errorf("%s review=%v: %s, want %s", c.t.State, c.review, got, c.want)
		}
	}
}
