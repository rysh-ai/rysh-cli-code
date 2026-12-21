// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/review"
)

// SC-C2 (G3 part 2): the review door's PR status, conflict help, and the
// policy-gated merge with its records. Design out/surpass-c2-design.md;
// security-lead GO with G3-1..G3-4 (ledger 438).

// reviewMetaMerge* are merge_approve's progress stamps (reserved, like the
// approve ones: only the daemon writes them).
const (
	reviewMetaMergeState  = "review.merge.state"
	reviewMetaMergeDetail = "review.merge.detail"
)

// prContext is what every PR operation of a pane needs: its worktree, the
// repository and branch it is on, the GitHub client, and the PR number (0:
// none yet).
type prContext struct {
	dir    string
	target review.Target
	gh     *review.GitHub
}

func (s *reviewService) prContext(ctx context.Context, snap *domain.PaneSnapshot) (prContext, error) {
	if snap == nil {
		return prContext{}, review.ErrPaneGone
	}
	dir := reviewPaneDir(*snap)
	if dir == "" {
		return prContext{}, review.ErrNoWorktree
	}
	base, err := review.ResolveBase(ctx, dir, "", snap.Meta[reviewMetaBase])
	if err != nil {
		return prContext{}, err
	}
	t, err := review.ResolveTarget(ctx, dir, base)
	if err != nil {
		return prContext{}, err
	}
	gh, err := review.NewGitHub(t.Owner, t.Name)
	if err != nil {
		return prContext{}, err
	}
	return prContext{dir: dir, target: t, gh: gh}, nil
}

// planInput is review.PlanInput for the pane.
func (s *reviewService) planInput(pc prContext, snap *domain.PaneSnapshot, method string) review.PlanInput {
	if method == "" {
		method = "merge"
	}
	in := review.PlanInput{
		GH: pc.gh, Target: pc.target, PRURL: snap.Meta[reviewMetaPRURL], Method: method,
		Todos: func() ([]string, error) { return s.store.OpenTodos(snap.ID) }, Records: s.records,
	}
	if s.shellRules != nil {
		rules := s.shellRules()
		in.ShellDeny = func(cmd string) (string, bool) {
			v, id := rules.Verdict(cmd)
			return id, v == policy.ShellDeny
		}
	}
	if s.mergeRules != nil {
		in.Rules = s.mergeRules()
	} else {
		in.Rules.Err = errors.New("no policy reader")
		in.Rules.Source = "unreadable"
	}
	return in
}

// prRead answers the reads: pr_status, pr_conflicts, merge_plan, merge_records.
func (s *reviewService) prRead(ctx context.Context, op string, p reviewParams, snap *domain.PaneSnapshot) (any, error) {
	pc, err := s.prContext(ctx, snap)
	if err != nil {
		return nil, err
	}
	switch op {
	case "merge_records":
		rs, err := s.records.List(pc.target.Repo())
		if err != nil {
			return nil, err
		}
		return map[string]any{"repo": pc.target.Repo(), "records": rs}, nil
	case "merge_plan":
		return review.PlanMerge(ctx, s.planInput(pc, snap, p.Method))
	}
	n, err := review.FindPRFor(ctx, pc.gh, pc.target, snap.Meta[reviewMetaPRURL])
	if err != nil && !errors.Is(err, review.ErrNoPR) {
		return nil, err
	}
	st, err := review.ReadPRStatus(ctx, pc.gh, n)
	if err != nil {
		return nil, err
	}
	if op == "pr_status" {
		if s.prWatch != nil {
			s.prWatch.Touch(snap.ID, review.PRFingerprint(st), time.Now())
		}
		// After the fingerprint: the poll's fingerprint has no ci_fix.
		st.CIFix = s.ciFixState(snap.ID)
		return st, nil
	}
	// pr_conflicts: against the PR's base when there is a PR, else the
	// review base's branch.
	baseBranch, remoteSHA := pc.target.BaseRef, ""
	if st.PR != nil {
		baseBranch, remoteSHA = st.PR.Base, st.PR.BaseSHA
	}
	if baseBranch == "" {
		return nil, fmt.Errorf("%w: no PR base to check conflicts against", review.ErrBadBase)
	}
	return review.ReadConflicts(ctx, pc.dir, pc.target.Remote, baseBranch, remoteSHA)
}

// prFingerprint is the pane's PR status fingerprint, for the pr_changed poll.
func (s *reviewService) prFingerprint(ctx context.Context, snap *domain.PaneSnapshot) (string, error) {
	pc, err := s.prContext(ctx, snap)
	if err != nil {
		return "", err
	}
	n, err := review.FindPRFor(ctx, pc.gh, pc.target, snap.Meta[reviewMetaPRURL])
	if err != nil && !errors.Is(err, review.ErrNoPR) {
		return "", err
	}
	st, err := review.ReadPRStatus(ctx, pc.gh, n)
	if err != nil {
		return "", err
	}
	s.autoCISend(ctx, snap, pc, st)
	return review.PRFingerprint(st), nil
}

// ciFixPolicy is the merge: rules' CI-LOOP part, read fresh.
func (s *reviewService) ciFixPolicy() review.CIFixPolicy {
	if s.mergeRules == nil {
		return review.CIFixPolicy{Err: errors.New("no policy reader")}
	}
	r := s.mergeRules()
	return review.CIFixPolicy{Auto: r.CIAutofix, MaxTries: r.CIMaxTries, Err: r.Err}
}

// ciFixState is pr_status's ci_fix for the pane.
func (s *reviewService) ciFixState(paneID string) *review.CIFixState {
	pol := s.ciFixPolicy()
	n, _ := s.store.CIFixTries(paneID)
	return &review.CIFixState{Tries: n, MaxTries: pol.Cap(), Auto: pol.Err == nil && pol.Auto}
}

// ciSend sends the agent the log of the failed check run id on the PR's head,
// read fresh, as one framed message through the same doors as review_send.
func (s *reviewService) ciSend(ctx context.Context, snap *domain.PaneSnapshot, id int64) (any, error) {
	if s.deliver == nil {
		return nil, errors.New("review: no delivery to the agent")
	}
	pc, err := s.prContext(ctx, snap)
	if err != nil {
		return nil, err
	}
	n, err := review.FindPRFor(ctx, pc.gh, pc.target, snap.Meta[reviewMetaPRURL])
	if err != nil && !errors.Is(err, review.ErrNoPR) {
		return nil, err
	}
	st, err := review.ReadPRStatus(ctx, pc.gh, n)
	if err != nil {
		return nil, err
	}
	return s.ciSendCheck(ctx, snap, pc, st, id, false)
}

// ciSendCheck counts the try (refusing at the cap, and for auto a check run
// already sent), then reads the log and delivers it. A try is counted before
// the read, so a failed read or delivery still spends it (fails closed).
func (s *reviewService) ciSendCheck(ctx context.Context, snap *domain.PaneSnapshot, pc prContext, st review.PRStatus, id int64, auto bool) (map[string]any, error) {
	var c review.Check
	for _, x := range st.Checks {
		if id > 0 && x.ID == id && x.State == "failure" {
			c = x
		}
	}
	if c.ID == 0 {
		return nil, fmt.Errorf("%w: check run %d is not a failed check on the pull request's head", review.ErrNoCheck, id)
	}
	if !s.beginSend(snap.ID) {
		return nil, errors.New("review: a send to this pane is already running")
	}
	defer s.endSend(snap.ID)
	pol := s.ciFixPolicy()
	tries, err := s.store.CIFixTryFor(snap.ID, pol.Cap(), id, auto)
	if err != nil {
		return nil, err
	}
	log, err := pc.gh.CheckLog(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.deliver(ctx, snap.ID, review.ComposeCIFeedback(c, log, review.MaxFeedbackBytes)); err != nil {
		return nil, err
	}
	return map[string]any{"sent": true, "check": c.Name, "tries": tries, "max_tries": pol.Cap()}, nil
}

// autoCISend is the poll's auto send: only from a policy that loaded with
// ci_autofix on (org file only), below the cap, the first failed check run not
// sent before, one per poll. It runs only while a panel holds the PR watch.
func (s *reviewService) autoCISend(ctx context.Context, snap *domain.PaneSnapshot, pc prContext, st review.PRStatus) {
	if s.deliver == nil || snap == nil {
		return
	}
	pol := s.ciFixPolicy()
	tries, err := s.store.CIFixTries(snap.ID)
	if err != nil || !pol.AutoSend(tries) {
		return
	}
	for _, c := range st.Checks {
		if c.ID == 0 || c.State != "failure" {
			continue
		}
		_, err := s.ciSendCheck(ctx, snap, pc, st, c.ID, true)
		if errors.Is(err, review.ErrAlreadySent) {
			continue
		}
		if err != nil {
			slog.Warn("review: CI auto send failed", "pane_id", snap.ID, "check_id", c.ID, "error", review.Code(err))
		}
		return
	}
}

// conflictSend sends the agent one framed note naming the conflicting files,
// through the same courier doors as review_send (never the PTY).
func (s *reviewService) conflictSend(ctx context.Context, snap *domain.PaneSnapshot) (any, error) {
	res, err := s.prRead(ctx, "pr_conflicts", reviewParams{}, snap)
	if err != nil {
		return nil, err
	}
	c := res.(review.Conflicts)
	if s.deliver == nil {
		return nil, errors.New("review: no delivery to the agent")
	}
	if !s.beginSend(snap.ID) {
		return nil, errors.New("review: a send to this pane is already running")
	}
	defer s.endSend(snap.ID)
	base := "the base"
	if pc, err := s.prContext(ctx, snap); err == nil && pc.target.BaseRef != "" {
		base = pc.target.BaseRef
	}
	if err := s.deliver(ctx, snap.ID, review.ComposeConflictNote(c, base)); err != nil {
		return nil, err
	}
	return map[string]any{"sent": true, "files": len(c.Files)}, nil
}

// mergeApprove merges the pane's PR if the plan the reviewer confirmed still
// holds and its gate is open, and records the decision either way. The
// caller holds the pane's approve slot.
func (s *reviewService) mergeApprove(ctx context.Context, snap *domain.PaneSnapshot, p reviewParams) (any, error) {
	pc, err := s.prContext(ctx, snap)
	if err != nil {
		return nil, err
	}
	s.stamp(snap.ID, reviewMetaMergeState, "running")
	by := review.RecordBy{Door: "app", Pane: snap.ID, Name: "owner"}
	if p.Door == "login" && p.Login != "" {
		by.Door, by.Name = "login", p.Login
	}
	res, err := review.ApproveMerge(ctx, s.planInput(pc, snap, p.Method), p.PlanToken, by)
	if by.Door == "login" {
		// The audit line of a remote approve (ledger 504 M-1): which PR at
		// which head, and how it ended; never its title or body.
		outcome := "merged"
		if err != nil {
			outcome = "refused: " + review.Code(err)
		}
		slog.Info("review: merge approve from the session owner's login", "pane_id", snap.ID,
			"repo", res.Repo, "pr", res.PR, "head", shortSHA(res.HeadSHA), "outcome", outcome)
	}
	if err != nil {
		s.stamp(snap.ID, reviewMetaMergeState, "failed")
		s.stamp(snap.ID, reviewMetaMergeDetail, clipDetail(err.Error()))
		return nil, err
	}
	s.noteMerged(res)
	s.stamp(snap.ID, reviewMetaMergeState, "done")
	s.stamp(snap.ID, reviewMetaMergeDetail, "merged "+res.MergeSHA)
	// STACKED-PR: the PRs stacked on this one now target its base.
	s.retargetChildren(ctx, pc.gh, snap, res.PR)
	return res, nil
}
