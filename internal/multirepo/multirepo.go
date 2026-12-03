// SPDX-License-Identifier: Apache-2.0

// Package multirepo is G8: one task across several repos (root
// out/cli-core-g8-design.md). A task names its repos; starting it makes one
// worktree per repo on branch task/<id>, all or nothing; one review lists the
// changes of every repo, each tagged with its repo's name; approve plans every
// repo, commits every repo, and only then pushes, in order, reporting each.
//
// The git work is internal/review's (G3b) and internal/worktree's; this
// package only sequences it across repos.
package multirepo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/review"
	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
	"github.com/rysh-ai/rysh-cli-code/internal/taskboard"
	"github.com/rysh-ai/rysh-cli-code/internal/worktree"
)

// taskID is the task id shape a branch name may carry.
var taskID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Name is a repo's name in a multi-repo task: its root's base name.
func Name(r taskboard.TaskRepo) string { return filepath.Base(r.Root) }

// Branch is the branch a task's worktrees are on.
func Branch(id string) string { return "task/" + id }

// Resolve turns the paths a user named into task repos: each must be inside a
// git work tree; each is recorded by its top level; no repo twice, and no two
// repos with the same name (so "<repo>:<path>" is unambiguous).
func Resolve(paths []string) ([]taskboard.TaskRepo, error) {
	if len(paths) == 0 {
		return nil, errors.New("multirepo: name at least one repo")
	}
	var out []taskboard.TaskRepo
	seenRoot, seenName := map[string]bool{}, map[string]bool{}
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		if !worktree.IsGitRepo(abs) {
			return nil, fmt.Errorf("multirepo: %s is not a git repo", p)
		}
		root, err := worktree.RepoRoot(abs)
		if err != nil {
			return nil, err
		}
		if real, err := filepath.EvalSymlinks(root); err == nil {
			root = real
		}
		r := taskboard.TaskRepo{Root: root}
		switch {
		case seenRoot[root]:
			return nil, fmt.Errorf("multirepo: %s is named twice", root)
		case seenName[Name(r)]:
			return nil, fmt.Errorf("multirepo: two repos are named %q", Name(r))
		}
		seenRoot[root], seenName[Name(r)] = true, true
		out = append(out, r)
	}
	return out, nil
}

// Start makes one worktree per repo on task/<id> at the repo's review base,
// and returns the repos with Base, Branch and Worktree set. Repos already
// started are kept as they are. Every repo is checked before anything is
// created; if a create fails, the worktrees made in this call are removed.
func Start(ctx context.Context, id string, repos []taskboard.TaskRepo) ([]taskboard.TaskRepo, error) {
	if !taskID.MatchString(id) {
		return nil, fmt.Errorf("multirepo: task id %q cannot name a branch", id)
	}
	branch := Branch(id)
	out := make([]taskboard.TaskRepo, len(repos))
	copy(out, repos)
	var todo []int
	for i, r := range out {
		if r.Worktree != "" {
			if _, err := os.Stat(r.Worktree); err != nil {
				return nil, fmt.Errorf("multirepo: %s: its worktree %s is gone", Name(r), r.Worktree)
			}
			continue
		}
		if !worktree.IsGitRepo(r.Root) {
			return nil, fmt.Errorf("multirepo: %s is not a git repo", r.Root)
		}
		base, err := review.ResolveBase(ctx, r.Root, "", "")
		if err != nil {
			return nil, fmt.Errorf("multirepo: %s: %w", Name(r), err)
		}
		if base.Source == "head" {
			// No upstream and no origin/HEAD: the remote branch of the one
			// checked out, when origin has it.
			if cur := worktree.CurrentBranch(r.Root); cur != "" && worktree.RefExists(r.Root, "refs/remotes/origin/"+cur) {
				base.Ref, base.Source = "origin/"+cur, "origin-branch"
			}
		}
		if base.Source == "head" || strings.HasPrefix(base.Ref, "-") {
			return nil, fmt.Errorf("multirepo: %s has no upstream to review against (set one, e.g. origin/main)", Name(r))
		}
		path := worktree.Dir(r.Root, branch)
		if _, err := os.Lstat(path); err == nil {
			return nil, fmt.Errorf("multirepo: %s: %s already exists", Name(r), path)
		}
		if worktree.BranchExists(r.Root, branch) {
			return nil, fmt.Errorf("multirepo: %s already has a branch %s", Name(r), branch)
		}
		out[i].Base, out[i].Branch, out[i].Worktree = base.Ref, branch, path
		todo = append(todo, i)
	}
	var made []int
	for _, i := range todo {
		r := out[i]
		if err := worktree.AddAt(r.Root, r.Worktree, r.Branch, r.Base); err != nil {
			for _, j := range made {
				_ = worktree.Remove(out[j].Root, out[j].Worktree, false)
				_ = worktree.DeleteBranch(out[j].Root, branch)
			}
			return nil, fmt.Errorf("multirepo: %s: %w", Name(r), err)
		}
		made = append(made, i)
	}
	return out, nil
}

func started(repos []taskboard.TaskRepo) error {
	if len(repos) == 0 {
		return errors.New("multirepo: the task names no repos")
	}
	for _, r := range repos {
		if r.Worktree == "" {
			return errors.New("multirepo: the task is not started (##task start)")
		}
	}
	return nil
}

func base(ctx context.Context, r taskboard.TaskRepo) (review.Base, error) {
	b, err := review.ResolveBase(ctx, r.Worktree, r.Base, "")
	if err != nil {
		return review.Base{}, fmt.Errorf("multirepo: %s: %w", Name(r), err)
	}
	return b, nil
}

// RepoFiles is one repo's part of the review.
type RepoFiles struct {
	Repo string
	List review.FileList
}

// Diff is the one review over every repo.
func Diff(ctx context.Context, repos []taskboard.TaskRepo) ([]RepoFiles, error) {
	if err := started(repos); err != nil {
		return nil, err
	}
	var out []RepoFiles
	for _, r := range repos {
		b, err := base(ctx, r)
		if err != nil {
			return nil, err
		}
		l, err := review.ListFiles(ctx, r.Worktree, b, review.Limits{})
		if err != nil {
			return nil, fmt.Errorf("multirepo: %s: %w", Name(r), err)
		}
		out = append(out, RepoFiles{Repo: Name(r), List: l})
	}
	return out, nil
}

// RepoPlan is one repo's approve plan.
type RepoPlan struct {
	Repo string
	Plan review.ApprovePlan
}

// Plan is the approve plan over every repo; Token covers all of them.
type Plan struct {
	Repos []RepoPlan
	Token string
}

// PlanApprove plans every repo, read-only.
func PlanApprove(ctx context.Context, repos []taskboard.TaskRepo, opt review.ApproveOptions) (Plan, error) {
	if err := started(repos); err != nil {
		return Plan{}, err
	}
	var p Plan
	h := sha256.New()
	for _, r := range repos {
		if err := copiedStaysOut(ctx, r); err != nil {
			return Plan{}, err
		}
		b, err := base(ctx, r)
		if err != nil {
			return Plan{}, err
		}
		o := opt
		o.Branch = r.Branch
		rp, err := review.PlanApprove(ctx, r.Worktree, b, o)
		if err != nil {
			return Plan{}, fmt.Errorf("multirepo: %s: %w", Name(r), err)
		}
		p.Repos = append(p.Repos, RepoPlan{Repo: Name(r), Plan: rp})
		fmt.Fprintf(h, "%s\x00%s\x00", Name(r), rp.Token)
	}
	p.Token = hex.EncodeToString(h.Sum(nil))
	return p, nil
}

// copiedStaysOut refuses a plan in which an env file the workspace copied could be committed (SC-E2,
// security-lead ledger 435): approve stages with `git add -A`, so each copied path must be untracked, unstaged and
// still git-ignored in the worktree.
func copiedStaysOut(ctx context.Context, r taskboard.TaskRepo) error {
	for _, p := range r.Copied {
		out, err := safegit.Command(ctx, "-C", r.Worktree, "ls-files", "--cached", "--", p).Output()
		if err != nil {
			return fmt.Errorf("multirepo: %s: check copied file %s: %w", Name(r), p, err)
		}
		if strings.TrimSpace(string(out)) != "" {
			return fmt.Errorf("multirepo: %s: copied file %s is tracked or staged; unstage it (git rm --cached) before approving", Name(r), p)
		}
		if _, err := os.Lstat(filepath.Join(r.Worktree, filepath.FromSlash(p))); err != nil {
			continue
		}
		if safegit.Command(ctx, "-C", r.Worktree, "check-ignore", "-q", "--", p).Run() != nil {
			return fmt.Errorf("multirepo: %s: copied file %s is no longer git-ignored, so approve would commit it", Name(r), p)
		}
	}
	return nil
}

// RepoResult is what approve did in one repo.
type RepoResult struct {
	Repo      string
	Committed bool
	Pushed    bool
	Result    review.ApproveResult
	Err       string
}

// Approve checks token against a fresh plan of every repo, commits every
// repo, and only then pushes each in order (opening its PR). A failure before
// the pushes pushes nothing; a push failure stops the pushes that follow,
// and each repo's result says what happened to it.
func Approve(ctx context.Context, repos []taskboard.TaskRepo, opt review.ApproveOptions, token string) ([]RepoResult, error) {
	p, err := PlanApprove(ctx, repos, opt)
	if err != nil {
		return nil, err
	}
	if token == "" || p.Token != token {
		return nil, fmt.Errorf("%w: a repo changed since the plan you confirmed; plan again", review.ErrStale)
	}
	results := make([]RepoResult, len(repos))
	staged := make([]review.Staged, len(repos))
	for i, r := range repos {
		results[i].Repo = Name(r)
	}
	for i, r := range repos {
		b, err := base(ctx, r)
		if err == nil {
			o := opt
			o.Branch = r.Branch
			staged[i], err = review.ApproveCommit(ctx, r.Worktree, b, o, p.Repos[i].Plan.Token)
		}
		if err != nil {
			results[i].Err = err.Error()
			return results, fmt.Errorf("multirepo: %s: %w (nothing was pushed)", Name(r), err)
		}
		results[i].Committed, results[i].Result = staged[i].Result.Committed, staged[i].Result
	}
	for i := range repos {
		res, err := staged[i].Publish(ctx)
		results[i].Result = res
		if err != nil {
			results[i].Err = err.Error()
			results[i].Pushed = res.Pushed
			return results, fmt.Errorf("multirepo: %s: %w", results[i].Repo, err)
		}
		results[i].Pushed = true
	}
	return results, nil
}
