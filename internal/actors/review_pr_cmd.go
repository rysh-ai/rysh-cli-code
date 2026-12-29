// SPDX-License-Identifier: Apache-2.0

package actors

// review_pr_cmd.go — design 139: the `##review pr` command, which puts the
// review_pr.go blocks to work. `##review pr <n>` checks the plan, reads the
// PR, makes the reviewer's worktree, writes the diff into it and starts the
// gated reviewer claude in the issuing pane; `##review pr <n> post` reads
// the findings from that reviewer's launch transcript and posts one COMMENT
// review.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/rysh-ai/rysh-cli-code/internal/review"
	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
)

// reviewPRUsage is the `##review pr` usage line.
const reviewPRUsage = "##review pr <n> [claude flags…] | ##review pr <n> post [<head sha>]  review pull request n in this pane; post its findings"

// reviewPRRun is one `##review pr` call with its seams: the daemon fills
// them from the workspace (reviewPRRunFor), tests with fakes.
type reviewPRRun struct {
	ryshDir         string
	repoDir         string // the issuing pane's directory: the repository the PR is on
	foreground      string // what the pane runs now; "" is its shell
	sandboxRequired bool   // the workspace requires a sandbox: a reviewer cannot carry one
	gitHub          func(ctx context.Context, repoDir string) (reviewPRGitHub, error)
	planCheck       func() error
	newSession      func() string
	prompt          func() (string, error) // the editable review-pr action text
	stagePrompt     func(data []byte) (string, error)
	exec            func(line string) error  // types the launch line into the pane
	mark            func(value string) error // sets the pane's review.pr meta
	stamp           func(sid, wt string)     // the pane's agent stamp; nil stamps nothing
	transcript      func(sid string) (string, error)
}

// parseReviewPRArgs reads `<n> [post [<head sha>]]` or `<n> [claude flags…]`.
func parseReviewPRArgs(args []string) (n int, post bool, head, agentArgs string, err error) {
	if len(args) == 0 {
		return 0, false, "", "", errors.New("needs a pull request number")
	}
	n, err = strconv.Atoi(args[0])
	if err != nil || n <= 0 || strconv.Itoa(n) != args[0] {
		return 0, false, "", "", fmt.Errorf("%q is not a pull request number", args[0])
	}
	rest := args[1:]
	if len(rest) > 0 && rest[0] == "post" {
		switch {
		case len(rest) > 2:
			return 0, false, "", "", errors.New("post takes at most the head sha")
		case len(rest) == 2 && !reviewPRSHA.MatchString(rest[1]):
			return 0, false, "", "", errors.New("post takes the full head sha")
		case len(rest) == 2:
			head = rest[1]
		}
		return n, true, head, "", nil
	}
	return n, false, "", strings.Join(rest, " "), nil
}

// start launches the reviewer of PR n in the pane. Every refusal before the
// worktree changes nothing; a failure after it removes the worktree again.
func (r *reviewPRRun) start(ctx context.Context, n int, agentArgs string) (string, error) {
	if r.planCheck == nil {
		return "", errors.New("review pr: no plan check: no reviewer was started")
	}
	if err := r.planCheck(); err != nil {
		return "", fmt.Errorf("review pr: %w: no reviewer was started", err)
	}
	if r.foreground != "" {
		return "", fmt.Errorf("review pr: this pane is already running %q — exit it first, or open a new pane", r.foreground)
	}
	if r.sandboxRequired {
		return "", errors.New("review pr: this workspace requires a sandbox, and a pull request reviewer cannot carry one")
	}
	args, why := reviewPRAgentArgs(nativeAgentClaude, agentArgs, "")
	if why != "" {
		return "", errors.New(why)
	}
	if r.ryshDir == "" {
		return "", errors.New("review pr: no rysh dir to keep the reviewer's worktree in")
	}
	gh, err := r.gitHub(ctx, r.repoDir)
	if err != nil {
		return "", err
	}
	pr, err := gh.PR(ctx, n)
	if err != nil {
		return "", err
	}
	if pr.State != "open" {
		return "", fmt.Errorf("review pr: pull request #%d is not open", n)
	}
	if !reviewPRSHA.MatchString(pr.HeadSHA) {
		return "", fmt.Errorf("review pr: pull request #%d has no full head sha", n)
	}
	files, err := gh.PRFiles(ctx, n)
	if err != nil {
		return "", err
	}
	tmpl, err := r.prompt()
	if err != nil {
		return "", fmt.Errorf("review pr: the review-pr action: %w", err)
	}
	wt, err := reviewPRWorktree(ctx, r.repoDir, r.ryshDir, n, pr.HeadSHA)
	if err != nil {
		return "", err
	}
	undo := func(e error) (string, error) {
		reviewPRDropWorktree(ctx, r.repoDir, wt)
		return "", e
	}
	if _, err := reviewPRWriteDiff(wt, files); err != nil {
		return undo(err)
	}
	staged, err := r.stagePrompt([]byte(reviewPRPrompt(tmpl, pr)))
	if err != nil {
		return undo(fmt.Errorf("review pr: could not stage the first prompt: %w", err))
	}
	sid := r.newSession()
	line := reviewPRLaunchCommand(nativeAgentClaude, sid, args, wt, staged)
	if err := reviewPRRecordLaunch(reviewPRStateDir(r.ryshDir), n, pr.HeadSHA, sid); err != nil {
		_ = os.Remove(staged)
		return undo(err)
	}
	if err := r.mark(fmt.Sprintf("%d@%s", n, pr.HeadSHA)); err != nil {
		_ = os.Remove(staged)
		return "", fmt.Errorf("review pr: could not mark the pane: %w", err)
	}
	if r.stamp != nil {
		r.stamp(sid, wt)
	}
	if err := r.exec(line); err != nil {
		_ = os.Remove(staged)
		return "", fmt.Errorf("review pr: could not start the reviewer in this pane: %w", err)
	}
	return fmt.Sprintf("starting the reviewer of pull request #%d at %.12s in this pane: plan-first, reads held to %s, no token; "+
		"when it has printed its findings: ##review pr %d post", n, pr.HeadSHA, wt, n), nil
}

// post posts the findings of the reviewer of PR n at head ("" = the one
// launched head not yet posted), read from its launch transcript only.
func (r *reviewPRRun) post(ctx context.Context, n int, head string) (string, error) {
	if r.ryshDir == "" {
		return "", errors.New("review pr: no rysh dir holds the reviewer's records")
	}
	state := reviewPRStateDir(r.ryshDir)
	if head == "" {
		var err error
		if head, err = reviewPRPendingHead(state, n); err != nil {
			return "", err
		}
	}
	sid, err := reviewPRLaunchSession(state, n, head)
	if err != nil {
		return "", err
	}
	path, err := r.transcript(sid)
	if err != nil {
		return "", fmt.Errorf("review pr: the reviewer's transcript: %w", err)
	}
	f, err := reviewPRFindingsFromClaude(path)
	if err != nil {
		return "", fmt.Errorf("review pr: no findings from the reviewer of pull request #%d yet: %w", n, err)
	}
	gh, err := r.gitHub(ctx, r.repoDir)
	if err != nil {
		return "", err
	}
	return reviewPRPost(ctx, r.planCheck, gh, state, n, head, f)
}

// reviewPRPendingHead is the one head of PR n with a launched reviewer and
// no posted review.
func reviewPRPendingHead(stateDir string, n int) (string, error) {
	es, err := os.ReadDir(stateDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("review pr: the reviewer records cannot be read")
	}
	var heads []string
	for _, e := range es {
		m := reviewPRLaunchFile.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() || m[1] != strconv.Itoa(n) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(stateDir, strings.TrimSuffix(e.Name(), ".session")+".posted")); err == nil {
			continue
		}
		heads = append(heads, m[2])
	}
	switch len(heads) {
	case 0:
		return "", fmt.Errorf("review pr: no reviewer of pull request #%d waits to post (##review pr %d starts one)", n, n)
	case 1:
		return heads[0], nil
	}
	short := make([]string, len(heads))
	for i, h := range heads {
		short[i] = h[:12]
	}
	return "", fmt.Errorf("review pr: pull request #%d has reviewers at %s: name one: ##review pr %d post <head sha>", n, strings.Join(short, ", "), n)
}

// reviewPRDropWorktree removes a reviewer worktree a failed start made.
func reviewPRDropWorktree(ctx context.Context, repoDir, wt string) {
	cmd := safegit.Command(ctx, "worktree", "remove", "--force", wt)
	cmd.Dir = repoDir
	_ = cmd.Run()
}

// reviewPRGitHubFor is the GitHub repository of repoDir's origin remote, with
// the daemon's token. The remote URL is never shown (it can carry a token).
func reviewPRGitHubFor(ctx context.Context, repoDir string) (reviewPRGitHub, error) {
	cmd := safegit.Command(ctx, "remote", "get-url", "origin")
	cmd.Dir = repoDir
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return nil, errors.New("review pr: this pane's directory is not a repository with an origin remote")
	}
	api, err := review.APIBase()
	if err != nil {
		return nil, err
	}
	owner, name, err := review.PRTarget(strings.TrimSpace(string(out)), api)
	if err != nil {
		return nil, errors.New("review pr: the origin remote is not a repository on the configured GitHub")
	}
	return review.NewGitHub(owner, name)
}

// reviewPRRunFor is the `##review pr` run of originPane in repoDir.
func (w *WorkspaceActor) reviewPRRunFor(originPane, repoDir string) *reviewPRRun {
	return &reviewPRRun{
		ryshDir:    w.cfg.RyshDir,
		repoDir:    repoDir,
		gitHub:     reviewPRGitHubFor,
		planCheck:  w.reviewPRPlanCheck,
		newSession: uuid.NewString,
		prompt:     func() (string, error) { return loadActionPrompt(w.cfg.RyshDir, "review-pr") },
		stagePrompt: func(b []byte) (string, error) {
			return stageNativeAgentPrompt(nativeAgentPromptStageDir(), originPane, b)
		},
		exec: func(line string) error { return w.sendPaneExec(originPane, line) },
		mark: func(v string) error { return sendPaneMetaAsDaemon(w.pub, originPane, reviewMetaPR, v) },
		stamp: func(sid, wt string) {
			w.stampNativeAgentMeta(originPane, nativeAgentClaude, wt, "", sid, true, "")
		},
		transcript: claudeTranscript,
	}
}

// handleReviewPR is `##review pr …`, in the issuing pane.
func (w *WorkspaceActor) handleReviewPR(out *strings.Builder, originPane string, args []string) {
	n, post, head, agentArgs, err := parseReviewPRArgs(args)
	if err != nil {
		ryshWriter(out).UsageLine(reviewPRUsage)
		w.failRyshUsage("##review pr: %v", err)
		return
	}
	snap := w.paneSnapshotByID(originPane)
	if snap == nil {
		fmt.Fprintf(out, "\n[review] review pr: no pane to run in\n")
		w.failRysh("##review pr: no pane %q", originPane)
		return
	}
	dir, _ := nativeAgentCwd(snap)
	r := w.reviewPRRunFor(originPane, dir)
	ctx, cancel := context.WithTimeout(context.Background(), reviewTimeout)
	defer cancel()
	var msg string
	if post {
		msg, err = r.post(ctx, n, head)
	} else {
		r.foreground = w.nativeAgentForeground(originPane)
		set, serr := w.agentSandboxSettings()
		r.sandboxRequired = serr != nil || set.Required
		msg, err = r.start(ctx, n, agentArgs)
	}
	if err != nil {
		fmt.Fprintf(out, "\n[review] %v\n", err)
		w.failRysh("##review pr: %v", err)
		return
	}
	fmt.Fprintf(out, "\n[review] %s\n", msg)
}
