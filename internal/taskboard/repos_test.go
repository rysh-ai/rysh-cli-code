// SPDX-License-Identifier: Apache-2.0

package taskboard

import "testing"

// G8: a task can name its repos at add, and only its claimant records the
// started worktrees; a task without repos reads as before.
func TestTaskRepos(t *testing.T) {
	s := openStore(t, testServer(t))
	plain, err := s.Add("plain", "", "pane:a")
	if err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Get(plain.ID); len(got.Repos) != 0 {
		t.Fatalf("a plain task has repos: %+v", got.Repos)
	}
	task, err := s.AddWithRepos("two repos", "", "pane:a", []TaskRepo{{Root: "/r/alpha"}, {Root: "/r/beta"}})
	if err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.Get(task.ID)
	if len(got.Repos) != 2 || got.Repos[1].Root != "/r/beta" {
		t.Fatalf("repos %+v", got.Repos)
	}
	started := []TaskRepo{{Root: "/r/alpha", Branch: "task/x", Worktree: "/w/a", Base: "origin/main"}, {Root: "/r/beta", Branch: "task/x", Worktree: "/w/b", Base: "origin/main"}}
	if _, err := s.SetRepos(task.ID, "pane:a", started); err == nil {
		t.Fatal("only the claimant records worktrees")
	}
	if _, err := s.Claim(task.ID, "pane:a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetRepos(task.ID, "pane:b", started); err == nil {
		t.Fatal("another pane recorded worktrees")
	}
	if _, err := s.SetRepos(task.ID, "pane:a", started); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Get(task.ID); got.Repos[0].Worktree != "/w/a" {
		t.Fatalf("%+v", got.Repos)
	}
	if _, err := s.SetRepos(task.ID, "pane:a", started[:1]); err == nil {
		t.Fatal("start may not change which repos a task has")
	}
}
