// SPDX-License-Identifier: Apache-2.0

package actors

// review_task.go — G8 (root out/cli-core-g8-design.md): `##review <sub> --task
// <id>` is ONE review over a multi-repo task's worktrees. Every file and
// comment carries its repo's name; approve plans every repo, commits every
// repo, and only then pushes each (internal/multirepo). The task's holder does
// not write or approve its own review, as a pane does not for its own.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/multirepo"
	"github.com/rysh-ai/rysh-cli-code/internal/review"
	"github.com/rysh-ai/rysh-cli-code/internal/taskboard"
)

// taskApproveTimeout bounds one task approve (every repo's commit and push).
const taskApproveTimeout = 10 * time.Minute

// taskApproveState is a task's last approve, for ##review status --task.
type taskApproveState struct {
	state, detail string
	lines         []string
}

// taskReviewKey is the comment store key for a task's review.
func taskReviewKey(id string) string { return "task-" + id }

func (s *reviewService) taskState(id string) (taskApproveState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.tasks[id]
	if !ok {
		return taskApproveState{}, false
	}
	return *st, true
}

func (s *reviewService) setTaskState(id string, st taskApproveState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tasks == nil {
		s.tasks = map[string]*taskApproveState{}
	}
	s.tasks[id] = &st
}

// beginTaskApprove marks a task's approve in flight (false: one already is).
func (s *reviewService) beginTaskApprove(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tasks == nil {
		s.tasks = map[string]*taskApproveState{}
	}
	if st := s.tasks[id]; st != nil && st.state == "running" {
		return false
	}
	s.tasks[id] = &taskApproveState{state: "running", detail: "committing every repo, then pushing each"}
	return true
}

// splitRepoPath splits "<repo>:<path>[:line…]" into the repo and the rest.
func splitRepoPath(s string) (string, string, error) {
	repo, rest, ok := strings.Cut(s, ":")
	if !ok || repo == "" || rest == "" {
		return "", "", fmt.Errorf("name the repo: <repo>:%s", s)
	}
	return repo, rest, nil
}

func taskRepoByName(t taskboard.Task, name string) (taskboard.TaskRepo, error) {
	for _, r := range t.Repos {
		if multirepo.Name(r) == name {
			return r, nil
		}
	}
	return taskboard.TaskRepo{}, fmt.Errorf("task %s has no repo %q", t.ID, name)
}

// taskCommentLine prints a stored task comment ("<repo>/<path>") as
// "<repo>:<path>".
func taskCommentLine(c review.Comment) string {
	if repo, p, ok := strings.Cut(c.Path, "/"); ok {
		c.Path = repo + ":" + p
	}
	return reviewCommentLine(c)
}

func (w *WorkspaceActor) handleTaskReview(out *strings.Builder, originPane, sub string, f reviewFlags, pos []string) {
	fail := func(err error) {
		fmt.Fprintf(out, "\n[review] %s: %v\n", review.Code(err), err)
		w.failRysh("##review %s --task %s: %v", sub, f.task, err)
	}
	ts, err := w.taskStore()
	if err != nil {
		fail(err)
		return
	}
	task, _, err := ts.Get(f.task)
	if err != nil {
		fail(err)
		return
	}
	if len(task.Repos) == 0 {
		fail(fmt.Errorf("task %s names no repos (##task add <title> --repo <path> …)", task.ID))
		return
	}
	svc := w.reviewSvc()
	key := taskReviewKey(task.ID)
	ctx, cancel := context.WithTimeout(context.Background(), reviewTimeout)
	defer cancel()

	switch sub {
	case "diff":
		files, err := multirepo.Diff(ctx, task.Repos)
		if err != nil {
			fail(err)
			return
		}
		if f.json {
			writeJSONLine(out, files)
			return
		}
		fmt.Fprintf(out, "\n[review] task %s: %d repo(s)\n", task.ID, len(files))
		for _, rf := range files {
			name := review.Printable(rf.Repo)
			fmt.Fprintf(out, "[review] %s: %s -> %s, %d file(s)\n", name, review.Printable(rf.List.Base.Ref), shortSHA(rf.List.Head.SHA), len(rf.List.Files)+rf.List.Omitted)
			for _, fe := range rf.List.Files {
				fmt.Fprintf(out, "  %s%s", name, reviewFileLine(fe)[1:])
			}
			if rf.List.Truncated {
				fmt.Fprintf(out, "  %s … %d more file(s) not listed\n", name, rf.List.Omitted)
			}
		}
		fmt.Fprintf(out, "[review] to approve: ##review approve --task %s <title> shows the plan for every repo\n", task.ID)
	case "file":
		if len(pos) != 1 {
			w.failRyshUsage("##review file --task needs one <repo>:<path>")
			ryshWriter(out).UsageLine("##review file --task <id> <repo>:<path> [--cursor N]")
			return
		}
		name, p, err := splitRepoPath(pos[0])
		if err == nil {
			var r taskboard.TaskRepo
			if r, err = taskRepoByName(task, name); err == nil && r.Worktree == "" {
				err = errors.New("the task is not started (##task start)")
			}
			if err == nil {
				var b review.Base
				if b, err = review.ResolveBase(ctx, r.Worktree, r.Base, ""); err == nil {
					var d review.FileDiff
					if d, err = review.ReadFileDiff(ctx, r.Worktree, b, p, "", f.cursor, review.Limits{}); err == nil {
						if f.json {
							writeJSONLine(out, d)
							return
						}
						fmt.Fprintf(out, "\n[review] %s:%s\n", review.Printable(name), review.Printable(d.Path))
						for _, h := range d.Hunks {
							fmt.Fprintf(out, "%s\n", review.Printable(h.Header))
							for _, ln := range h.Lines {
								fmt.Fprintf(out, "%s%s\n", ln.K, review.Printable(ln.T))
							}
						}
						return
					}
				}
			}
		}
		fail(err)
	case "comments":
		cs, err := svc.store.List(key)
		if err != nil {
			fail(err)
			return
		}
		if !f.all {
			open := cs[:0]
			for _, c := range cs {
				if c.State == "open" {
					open = append(open, c)
				}
			}
			cs = open
		}
		if f.json {
			writeJSONLine(out, cs)
			return
		}
		if len(cs) == 0 {
			fmt.Fprintf(out, "\n[review] task %s: no comments\n", task.ID)
			return
		}
		fmt.Fprintf(out, "\n[review] task %s: %d comment(s)\n", task.ID, len(cs))
		for _, c := range cs {
			fmt.Fprint(out, taskCommentLine(c))
		}
	case "status":
		st, ok := svc.taskState(task.ID)
		if !ok {
			fmt.Fprintf(out, "\n[review] task %s: no approve yet\n", task.ID)
			return
		}
		fmt.Fprintf(out, "\n[review] task %s approve: %s — %s\n", task.ID, st.state, review.Printable(st.detail))
		for _, ln := range st.lines {
			fmt.Fprintf(out, "  %s\n", ln)
		}
	case "comment", "resolve", "reopen", "delete", "approve":
		if task.ClaimedBy == "pane:"+originPane {
			fmt.Fprintf(out, "\n[review] the task's holder cannot write or approve its own review — run this from another pane\n")
			w.failRysh("##review %s --task %s: own review", sub, task.ID)
			return
		}
		switch sub {
		case "approve":
			w.taskApprove(out, svc, task, f, pos, fail)
		case "comment":
			if len(pos) < 2 {
				ryshWriter(out).UsageLine("##review comment --task <id> <repo>:<file>:<line>[-<end>] <text…>")
				w.failRyshUsage("##review comment --task needs <repo>:<file>:<line> and text")
				return
			}
			name, loc, err := splitRepoPath(pos[0])
			if err != nil {
				fail(err)
				return
			}
			if _, err := taskRepoByName(task, name); err != nil {
				fail(err)
				return
			}
			file, line, end, err := review.ParseLocation(loc)
			if err != nil {
				fail(err)
				return
			}
			c, err := svc.store.Add(key, review.Comment{
				Path: name + "/" + file, Line: line, EndLine: end, Side: f.side, Body: strings.Join(pos[1:], " "),
				Author: w.reviewAuthor(originPane), Via: reviewVia(originPane),
			})
			if err != nil {
				fail(err)
				return
			}
			fmt.Fprintf(out, "\n[review] comment %s on %s:%s:%d added to task %s's review\n", c.ID[:8], review.Printable(name), review.Printable(file), line, task.ID)
		default:
			if len(pos) != 1 {
				w.failRyshUsage("##review %s --task needs one comment id", sub)
				ryshWriter(out).UsageLine(fmt.Sprintf("##review %s --task <id> <comment id>", sub))
				return
			}
			var err error
			switch sub {
			case "resolve":
				err = svc.store.SetStateBy(key, pos[0], "resolved", reviewVia(originPane))
			case "reopen":
				err = svc.store.SetStateBy(key, pos[0], "open", reviewVia(originPane))
			default:
				err = svc.store.Delete(key, pos[0])
			}
			if err != nil {
				fail(err)
				return
			}
			fmt.Fprintf(out, "\n[review] comment %s: %sd\n", pos[0], strings.TrimSuffix(sub, "e"))
		}
	default:
		fmt.Fprintf(out, "\n[review] --task works with diff, file, comment, comments, resolve, reopen, delete, approve and status\n")
		w.failRyshUsage("##review %s does not take --task", sub)
	}
}

// taskApprove shows the plan for every repo, or (with --plan-token) runs the
// approve in the background: commit every repo, then push each.
func (w *WorkspaceActor) taskApprove(out *strings.Builder, svc *reviewService, task taskboard.Task, f reviewFlags, pos []string, fail func(error)) {
	title := strings.TrimSpace(strings.Join(pos, " "))
	if title == "" {
		ryshWriter(out).UsageLine("##review approve --task <id> [--draft] <title…>")
		w.failRyshUsage("##review approve --task needs a PR title")
		return
	}
	opt := review.ApproveOptions{Title: title, Base: f.prBase, Draft: f.draft}
	ctx, cancel := context.WithTimeout(context.Background(), reviewTimeout)
	defer cancel()
	plan, err := multirepo.PlanApprove(ctx, task.Repos, opt)
	if err != nil {
		fail(err)
		return
	}
	if f.planToken == "" {
		fmt.Fprintf(out, "\n[review] approve plan for task %s over %d repo(s) (nothing done yet):\n", task.ID, len(plan.Repos))
		for _, rp := range plan.Repos {
			p := rp.Plan
			fmt.Fprintf(out, "  %s  commit %d changed file(s), %d untracked, on top of %s; push %s -> %s; PR %s: %s -> %s\n",
				review.Printable(rp.Repo), p.Files, p.Untracked, shortSHA(p.Head), review.Printable(p.PushURL), review.Printable(p.Branch),
				review.Printable(p.Repo), review.Printable(p.Branch), review.Printable(p.Base))
		}
		fmt.Fprintf(out, "  every repo is committed before any is pushed\nplan_token %s\n[review] to do exactly this: ##review approve --task %s --plan-token %s %s\n",
			plan.Token, task.ID, plan.Token, review.Printable(title))
		return
	}
	if f.planToken != plan.Token {
		fail(fmt.Errorf("%w: a repo changed since the plan you confirmed; plan again", review.ErrStale))
		return
	}
	if !svc.beginTaskApprove(task.ID) {
		fail(errors.New("an approve of this task is already running"))
		return
	}
	repos, token := task.Repos, f.planToken
	go func() {
		actx, acancel := context.WithTimeout(context.Background(), taskApproveTimeout)
		defer acancel()
		results, err := multirepo.Approve(actx, repos, opt, token)
		st := taskApproveState{state: "done", detail: "every repo committed and pushed"}
		if err != nil {
			st = taskApproveState{state: "failed", detail: err.Error()}
		}
		done := map[string]bool{}
		for _, r := range results {
			done[r.Repo] = true
			ln := review.Printable(r.Repo) + "  "
			switch {
			case r.Pushed:
				ln += "pushed " + shortSHA(r.Result.Commit) + " -> " + review.Printable(r.Result.Branch)
				if r.Result.PR.URL != "" {
					ln += ", PR " + review.Printable(r.Result.PR.URL)
				}
			case r.Committed:
				ln += "committed " + shortSHA(r.Result.Commit) + ", not pushed"
			default:
				ln += "not pushed"
			}
			if r.Err != "" {
				ln += ": " + review.Printable(clipDetail(r.Err))
			}
			st.lines = append(st.lines, ln)
		}
		for _, r := range repos {
			if n := multirepo.Name(r); !done[n] {
				st.lines = append(st.lines, review.Printable(n)+"  not pushed")
			}
		}
		svc.setTaskState(task.ID, st)
	}()
	fmt.Fprintf(out, "\n[review] approving task %s over %d repo(s): commit every repo, then push each — see ##review status --task %s\n", task.ID, len(repos), task.ID)
}
