// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/courier"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/review"
)

// review.go — the daemon half of diff review (five-sprint plan rows G3a and
// G3b): an agent pane's worktree diff against its base, page by page, and
// reviewer comments on it. One implementation behind two doors: `##review`
// and the embedded web server's WS commands that the desktop panel uses.
//
// THE AGENT READS, OTHERS WRITE: the agent under review can read its diff and
// its comments, but cannot write, resolve, delete or send a comment on its
// own review. Comments reach the agent only by an explicit send (`##review
// send` from another pane, or review_send from a web client), as one framed
// message through the courier's doors (claude inbox, codex queue, rysh-native
// prompt inbox) — never typed into the PTY.

// reviewMetaBase / reviewMetaDir let a pane name its base and worktree when
// the defaults (branch upstream, agent.cwd) are not the right ones.
const (
	reviewMetaBase = "review.base"
	reviewMetaDir  = "review.dir"
	// reviewMetaPRURL is stamped on a pane when approve opens its PR;
	// approve's progress is review.approve.state (running|done|failed) and
	// review.approve.detail (the PR or the error).
	reviewMetaPRURL         = "review.pr_url"
	reviewMetaApproveState  = "review.approve.state"
	reviewMetaApproveDetail = "review.approve.detail"
	// STACKED-PR: what a later review needs to stack on this pane's PR, and
	// the pane this one is stacked on. Under review.approve.*, so reserved
	// (only approve writes them): an agent cannot point a stack elsewhere.
	reviewMetaPRNumber   = "review.approve.pr_number"
	reviewMetaBranch     = "review.approve.branch"
	reviewMetaRepo       = "review.approve.repo"
	reviewMetaParentPane = "review.approve.parent_pane"

	reviewTimeout = 60 * time.Second
	// reviewApproveTimeout bounds approve: a commit, a push and one API call.
	reviewApproveTimeout = 3 * time.Minute

	// diff_changed: a pane is polled every reviewWatchEvery for
	// reviewWatchLease after a panel's last diff read of it; a change still
	// moving is told after reviewWatchMaxWait at the latest.
	reviewWatchEvery = 2 * time.Second
	reviewWatchLease = 15 * time.Minute
	// reviewPRWatchEvery is how often a PR under a panel's lease is read
	// from GitHub for pr_changed (SC-C2).
	reviewPRWatchEvery = 60 * time.Second
	reviewWatchMaxWait = 10 * time.Second
)

// reviewWSOps are the operations the web door serves: the reads, and (G3b)
// the comment writes and the send to the agent.
var reviewWSOps = map[string]bool{
	"diff_files": true, "diff_file": true, "comment_list": true,
	"comment_add": true, "comment_state": true, "comment_delete": true, "review_send": true,
	"review_approve": true, "review_plan": true,
	// SC-C2: PR status, conflict help, the policy-gated merge and its records.
	"pr_status": true, "pr_conflicts": true, "conflict_send": true,
	"merge_plan": true, "merge_approve": true, "merge_records": true,
	// CI-LOOP: a failed check's log to the agent.
	"ci_send": true,
	// STACKED-PR: the panel's stack view (a read of the daemon's stamps).
	"review_stack": true,
}

// reviewWSWrites are the web door's writes.
var reviewWSWrites = map[string]bool{"comment_add": true, "comment_state": true, "comment_delete": true, "review_send": true, "review_approve": true, "review_plan": true, "conflict_send": true, "merge_approve": true, "ci_send": true}

// reviewService is the one implementation behind both doors.
type reviewService struct {
	store    *review.Store
	watch    *review.Watcher
	runWatch sync.Once
	// deliver hands text to the agent in a pane (the courier's doors in the
	// daemon; a fake in tests).
	deliver func(ctx context.Context, paneID, text string) error
	// approveFn is review.Approve (a fake in tests); stampMeta sets a pane
	// meta key.
	approveFn func(ctx context.Context, dir string, base review.Base, opt review.ApproveOptions, planToken string) (review.ApproveResult, error)
	planFn    func(ctx context.Context, dir string, base review.Base, opt review.ApproveOptions) (review.ApprovePlan, error)
	stampMeta func(paneID, key, value string)
	// findPane finds another pane of the workspace (a stack's parent).
	findPane func(id string) (domain.PaneSnapshot, bool)
	// listPanes is every pane of the workspace (a merged parent's children).
	listPanes func() []domain.PaneSnapshot
	// SC-C2: the merge records, and the merge: rules as on disk now.
	records    *review.Records
	mergeRules func() policy.MergeRules
	// shellRules is the shell verdict on disk now, for the SEC-REVIEW scan of
	// a merge plan (an added line it denies is a risky command).
	shellRules func() policy.ShellRules
	// prWatch polls the PR of a pane a panel read pr_status for, under the
	// same lease as the diff watch, and tells pr_changed.
	prWatch *review.Watcher

	mu        sync.Mutex
	approving map[string]bool // panes with an approve in flight
	sending   map[string]bool // panes with a send in flight
	// tasks is each multi-repo task's last approve (G8).
	tasks map[string]*taskApproveState
	// mergedSink takes each PR this daemon merged (TEAM-INSIGHTS,
	// review_insights.go); nil until the usage ledger is up.
	mergedSink func(url string, at time.Time)
}

// reviewParams are an operation's inputs (the WS command's data).
type reviewParams struct {
	RequestID string `json:"request_id,omitempty"`
	PaneID    string `json:"pane_id"`
	Path      string `json:"path,omitempty"`
	Base      string `json:"base,omitempty"`
	Token     string `json:"token,omitempty"`
	PlanToken string `json:"plan_token,omitempty"`
	Cursor    int    `json:"cursor,omitempty"`
	// Writes (G3b).
	ID      string   `json:"id,omitempty"`
	State   string   `json:"state,omitempty"`
	Line    int      `json:"line,omitempty"`
	EndLine int      `json:"end_line,omitempty"`
	Side    string   `json:"side,omitempty"`
	Body    string   `json:"body,omitempty"`
	IDs     []string `json:"ids,omitempty"`
	// review_approve: the PR (Body is its body).
	Title  string `json:"title,omitempty"`
	Branch string `json:"branch,omitempty"`
	PRBase string `json:"pr_base,omitempty"`
	Draft  bool   `json:"draft,omitempty"`
	// ParentPane stacks the PR on that pane's open review (STACKED-PR).
	ParentPane string `json:"parent_pane,omitempty"`
	// SC-C2: comment_add's blocking todo; merge_plan/merge_approve's method.
	Blocking bool   `json:"blocking,omitempty"`
	Method   string `json:"method,omitempty"`
	// merge_approve: the door it came through and the login behind it, set by
	// the web server (never the client's own value): "app", or "login" with the
	// session owner's login (C5-REMOTE).
	Door  string `json:"door,omitempty"`
	Login string `json:"login,omitempty"`
	// ci_send: the failed check run (CI-LOOP).
	CheckID int64 `json:"check_id,omitempty"`
}

// reviewPaneDir is where a pane's agent works: an explicit review.dir, else
// the agent's stamped cwd (session-persist keeps it current), else a fleet
// worktree, else the shell's own directory.
func reviewPaneDir(p domain.PaneSnapshot) string {
	d, _ := reviewPaneDirSource(p)
	return d
}

// reviewPaneDirSource is reviewPaneDir and where it came from. The first
// three are pane meta the agent under review can set itself, so the diff
// reply names the source (second-reader review 3): a reviewer who sees
// "review.dir" knows the agent pointed the review somewhere on purpose.
func reviewPaneDirSource(p domain.PaneSnapshot) (string, string) {
	for _, k := range []string{reviewMetaDir, metaAgentCwd, "fleet.worktree"} {
		if d := strings.TrimSpace(p.Meta[k]); d != "" {
			return d, k
		}
	}
	if d := strings.TrimSpace(p.ShellCwd); d != "" {
		return d, "shell"
	}
	return strings.TrimSpace(p.StartupDir), "startup"
}

// read runs a read operation for the pane snap.
func (s *reviewService) read(ctx context.Context, op string, p reviewParams, snap *domain.PaneSnapshot) (any, error) {
	if snap == nil {
		return nil, review.ErrPaneGone
	}
	dir := reviewPaneDir(*snap)
	if dir == "" {
		return nil, review.ErrNoWorktree
	}
	switch op {
	case "diff_files", "diff_file":
		base, err := review.ResolveBase(ctx, dir, p.Base, snap.Meta[reviewMetaBase])
		if err != nil {
			return nil, err
		}
		if op == "diff_files" {
			l, err := review.ListFiles(ctx, dir, base, review.DefaultLimits)
			_, l.DirSource = reviewPaneDirSource(*snap)
			return l, err
		}
		return review.ReadFileDiff(ctx, dir, base, p.Path, p.Token, p.Cursor, review.DefaultLimits)
	case "comment_list":
		cs, err := s.store.List(snap.ID)
		if err != nil {
			return nil, err
		}
		out := make([]review.Comment, 0, len(cs))
		hashes := map[string]string{}
		for _, c := range cs {
			if p.Path != "" && c.Path != p.Path {
				continue
			}
			h, ok := hashes[c.Path]
			if !ok {
				h, _ = review.FileHash(ctx, dir, c.Path)
				hashes[c.Path] = h
			}
			c.Outdated = h != c.FileHash
			out = append(out, c)
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown review operation %q", op)
}

// addComment stores a comment on snap's review, anchored at its HEAD and the
// file's hash (what comment_list's outdated compares against).
func (s *reviewService) addComment(ctx context.Context, snap *domain.PaneSnapshot, c review.Comment) (review.Comment, error) {
	if snap == nil {
		return review.Comment{}, review.ErrPaneGone
	}
	dir := reviewPaneDir(*snap)
	if dir == "" {
		return review.Comment{}, review.ErrNoWorktree
	}
	c.AnchorSHA, _ = review.HeadSHA(ctx, dir)
	c.FileHash, _ = review.FileHash(ctx, dir, c.Path)
	return s.store.Add(snap.ID, c)
}

// send delivers the pane's open comments — or the ones named by ids (full or
// an 8+ character prefix; a sent one may be sent again) — to the agent in
// that pane as one message, and marks the delivered ones sent. Nothing is
// marked unless the delivery succeeded. It returns the ids sent and the ids
// left for a later send (over the message cap).
func (s *reviewService) send(ctx context.Context, snap *domain.PaneSnapshot, reviewer string, ids []string) ([]string, []string, error) {
	if snap == nil {
		return nil, nil, review.ErrPaneGone
	}
	if s.deliver == nil {
		return nil, nil, errors.New("review: no way to reach the pane's agent")
	}
	if !s.beginSend(snap.ID) {
		return nil, nil, errors.New("review: a send to this pane is already running")
	}
	defer s.endSend(snap.ID)
	cs, err := s.store.List(snap.ID)
	if err != nil {
		return nil, nil, err
	}
	var pick []review.Comment
	if len(ids) == 0 {
		for _, c := range cs {
			if c.State == "open" {
				pick = append(pick, c)
			}
		}
	} else {
		for _, id := range ids {
			var hit []review.Comment
			for _, c := range cs {
				if c.ID == id || (len(id) >= 8 && strings.HasPrefix(c.ID, id)) {
					hit = append(hit, c)
				}
			}
			switch {
			case len(hit) != 1:
				return nil, nil, fmt.Errorf("review: comment id %q names %d comments on this pane", id, len(hit))
			case hit[0].State == "resolved":
				return nil, nil, fmt.Errorf("review: comment %q is resolved; reopen it to send it", id)
			}
			pick = append(pick, hit[0])
		}
	}
	if len(pick) == 0 {
		return nil, nil, errors.New("review: no open comments to send")
	}
	base := review.Base{Ref: snap.Meta[reviewMetaBase]}
	if dir := reviewPaneDir(*snap); dir != "" {
		if b, err := review.ResolveBase(ctx, dir, "", snap.Meta[reviewMetaBase]); err == nil {
			base = b
		}
	}
	text, in, left := review.ComposeFeedback(pick, reviewer, base, review.MaxFeedbackBytes)
	if len(in) == 0 {
		return nil, left, errors.New("review: the first comment does not fit in one message")
	}
	if err := s.deliver(ctx, snap.ID, text); err != nil {
		return nil, nil, fmt.Errorf("review: not delivered to the pane's agent: %w", err)
	}
	if err := s.store.MarkSent(snap.ID, in, time.Now().UnixMilli()); err != nil {
		return in, left, fmt.Errorf("review: delivered, but not marked sent: %w", err)
	}
	if left == nil {
		left = []string{}
	}
	return in, left, nil
}

// approve commits the pane's worktree, pushes its branch and opens the PR
// (review.Approve), against the pane's review base; the PR URL is stamped on
// the pane. Callers hold the pane's approve slot (beginApprove).
func (s *reviewService) approve(ctx context.Context, snap *domain.PaneSnapshot, opt review.ApproveOptions, token string) (review.ApproveResult, error) {
	return s.approveStack(ctx, snap, opt, token, "")
}

// withParent fills opt.Parent from the parent pane's own approve stamps
// (STACKED-PR): its branch, repo and PR number as the daemon wrote them when
// that pane's PR opened. It returns the parent's pane id ("" stacks on
// nothing). find looks the pane up (nil: s.findPane, the bus lookup the web
// door uses; ##review runs on the workspace actor and passes its own).
func (s *reviewService) withParent(child *domain.PaneSnapshot, parentID string, opt *review.ApproveOptions, find func(string) (domain.PaneSnapshot, bool)) (string, error) {
	parentID = strings.TrimSpace(parentID)
	if parentID == "" {
		return "", nil
	}
	if find == nil {
		find = s.findPane
	}
	if find == nil {
		return "", errors.New("review: no parent review lookup here")
	}
	ps, ok := find(parentID)
	if !ok {
		return "", fmt.Errorf("review: no parent review pane %s", review.Printable(parentID))
	}
	if child != nil && ps.ID == child.ID {
		return "", errors.New("review: a pane cannot be its own parent review")
	}
	if isMirrorReviewPane(ps.ID) || isMirrorReviewPane(parentID) {
		return "", fmt.Errorf("review: pane %s is a mirror of another machine's pane, not a parent review here", shortID(ps.ID))
	}
	n, err := strconv.Atoi(ps.Meta[reviewMetaPRNumber])
	if err != nil || n <= 0 || ps.Meta[reviewMetaBranch] == "" || ps.Meta[reviewMetaRepo] == "" {
		return "", fmt.Errorf("review: pane %s has no open PR to stack on (approve it first)", shortID(ps.ID))
	}
	opt.Parent = &review.ParentReview{Repo: ps.Meta[reviewMetaRepo], Branch: ps.Meta[reviewMetaBranch], PR: n}
	return ps.ID, nil
}

// approveStack is approve with the pane its PR is stacked on (parentPane,
// "" for none), stamped on the pane once the PR is open.
func (s *reviewService) approveStack(ctx context.Context, snap *domain.PaneSnapshot, opt review.ApproveOptions, token, parentPane string) (review.ApproveResult, error) {
	if snap == nil {
		return review.ApproveResult{}, review.ErrPaneGone
	}
	dir := reviewPaneDir(*snap)
	if dir == "" {
		return review.ApproveResult{}, review.ErrNoWorktree
	}
	base, err := review.ResolveBase(ctx, dir, "", snap.Meta[reviewMetaBase])
	if err != nil {
		return review.ApproveResult{}, err
	}
	// Approve acts only on the plan the reviewer confirmed (G3b second
	// read): review.Approve re-plans and re-checks that token against the
	// exact tree it commits. The origin pane is self-asserted, so this — not
	// who asks — is what approve rests on.
	if token == "" {
		err := fmt.Errorf("%w: approve needs the plan_token of the plan you confirmed (review_plan, or ##review approve without --plan-token)", review.ErrStale)
		s.stampFailed(snap.ID, err)
		return review.ApproveResult{}, err
	}
	fn := s.approveFn
	if fn == nil {
		fn = review.Approve
	}
	res, err := fn(ctx, dir, base, opt, token)
	// Where it committed, for the confirmation (channels' G3b note): the
	// directory may come from pane meta the agent set.
	_, res.DirSource = reviewPaneDirSource(*snap)
	if err != nil {
		s.stampFailed(snap.ID, err)
		return res, err
	}
	s.stamp(snap.ID, reviewMetaPRURL, res.PR.URL)
	s.stamp(snap.ID, reviewMetaPRNumber, strconv.Itoa(res.PR.Number))
	s.stamp(snap.ID, reviewMetaBranch, res.Branch)
	s.stamp(snap.ID, reviewMetaRepo, res.Repo)
	s.stamp(snap.ID, reviewMetaParentPane, parentPane)
	s.stamp(snap.ID, reviewMetaApproveState, "done")
	s.stamp(snap.ID, reviewMetaApproveDetail, fmt.Sprintf("PR #%d %s", res.PR.Number, res.PR.URL))
	return res, nil
}

// beginApprove takes the pane's approve slot; false if one is in flight.
func (s *reviewService) beginApprove(paneID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.approving == nil {
		s.approving = map[string]bool{}
	}
	if s.approving[paneID] {
		return false
	}
	s.approving[paneID] = true
	s.stamp(paneID, reviewMetaApproveState, "running")
	s.stamp(paneID, reviewMetaApproveDetail, "commit, push, open the PR")
	return true
}

func (s *reviewService) endApprove(paneID string) {
	s.mu.Lock()
	delete(s.approving, paneID)
	s.mu.Unlock()
}

// approveAsync runs approve off the caller's goroutine — ##review runs on the
// workspace actor, which a push must not hold for minutes. Progress is
// stamped on the pane (##review status reads it); done, if set, runs at the
// end.
func (s *reviewService) approveAsync(snap *domain.PaneSnapshot, opt review.ApproveOptions, token string, done func()) error {
	return s.approveAsyncStack(snap, opt, token, "", done)
}

func (s *reviewService) approveAsyncStack(snap *domain.PaneSnapshot, opt review.ApproveOptions, token, parentPane string, done func()) error {
	if snap == nil {
		return review.ErrPaneGone
	}
	if !s.beginApprove(snap.ID) {
		return errors.New("review: an approve of this pane is already running")
	}
	cp := *snap
	go func() {
		defer func() {
			s.endApprove(cp.ID)
			if done != nil {
				done()
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), reviewApproveTimeout)
		defer cancel()
		_, _ = s.approveStack(ctx, &cp, opt, token, parentPane)
	}()
	return nil
}

func (s *reviewService) stampFailed(paneID string, err error) {
	s.stamp(paneID, reviewMetaApproveState, "failed")
	s.stamp(paneID, reviewMetaApproveDetail, clipDetail(err.Error()))
}

func (s *reviewService) stamp(paneID, k, v string) {
	if s.stampMeta != nil {
		s.stampMeta(paneID, k, v)
	}
}

// clipDetail keeps an error short enough for one meta value.
func clipDetail(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// plan is approve's plan for the pane (review.PlanApprove), read-only: what
// the reviewer confirms before approving. A "running" approve state with no
// approve behind it (the daemon died mid-approve) is cleared here, so it
// cannot disable Approve forever.
func (s *reviewService) plan(ctx context.Context, snap *domain.PaneSnapshot, opt review.ApproveOptions) (review.ApprovePlan, error) {
	if snap == nil {
		return review.ApprovePlan{}, review.ErrPaneGone
	}
	s.mu.Lock()
	inFlight := s.approving[snap.ID]
	s.mu.Unlock()
	if snap.Meta[reviewMetaApproveState] == "running" && !inFlight {
		s.stamp(snap.ID, reviewMetaApproveState, "failed")
		s.stamp(snap.ID, reviewMetaApproveDetail, "interrupted: the daemon stopped during the approve; plan again")
	}
	dir := reviewPaneDir(*snap)
	if dir == "" {
		return review.ApprovePlan{}, review.ErrNoWorktree
	}
	base, err := review.ResolveBase(ctx, dir, "", snap.Meta[reviewMetaBase])
	if err != nil {
		return review.ApprovePlan{}, err
	}
	fn := s.planFn
	if fn == nil {
		fn = review.PlanApprove
	}
	return fn(ctx, dir, base, opt)
}

// beginSend / endSend: one send per pane at a time (G3b second read 7).
func (s *reviewService) beginSend(paneID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sending == nil {
		s.sending = map[string]bool{}
	}
	if s.sending[paneID] {
		return false
	}
	s.sending[paneID] = true
	return true
}

func (s *reviewService) endSend(paneID string) {
	s.mu.Lock()
	delete(s.sending, paneID)
	s.mu.Unlock()
}

// webWrite runs one of the web door's writes (G3b). Its author is the web
// user; the pane under review is never a web client, so the own-review rule
// of ##review has nothing to check here.
func (s *reviewService) webWrite(ctx context.Context, op string, p reviewParams, snap *domain.PaneSnapshot) (any, error) {
	if snap == nil {
		return nil, review.ErrPaneGone
	}
	switch op {
	case "comment_add":
		side := p.Side
		if side == "" {
			side = "new"
		}
		if p.Blocking && p.Path == "" && p.Line == 0 {
			side = "" // a whole-change todo
		}
		return s.addComment(ctx, snap, review.Comment{
			Path: p.Path, Line: p.Line, EndLine: p.EndLine, Side: side, Body: p.Body, Blocking: p.Blocking,
			Author: review.Author{Kind: "user", Name: "web"}, Via: "web",
		})
	case "comment_state":
		if err := s.store.SetStateBy(snap.ID, p.ID, p.State, "web"); err != nil {
			return nil, err
		}
		return map[string]any{"id": p.ID, "state": p.State}, nil
	case "comment_delete":
		if err := s.store.Delete(snap.ID, p.ID); err != nil {
			return nil, err
		}
		return map[string]any{"id": p.ID, "deleted": true}, nil
	case "review_plan":
		opt := review.ApproveOptions{Title: p.Title, Body: p.Body, Branch: p.Branch, Base: p.PRBase, Draft: p.Draft}
		if _, err := s.withParent(snap, p.ParentPane, &opt, nil); err != nil {
			return nil, err
		}
		pl, err := s.plan(ctx, snap, opt)
		if err != nil {
			return nil, err
		}
		_, src := reviewPaneDirSource(*snap)
		return map[string]any{"plan": pl, "dir_source": src}, nil
	case "review_approve":
		opt := review.ApproveOptions{Title: p.Title, Body: p.Body, Branch: p.Branch, Base: p.PRBase, Draft: p.Draft}
		parent, err := s.withParent(snap, p.ParentPane, &opt, nil)
		if err != nil {
			return nil, err
		}
		if !s.beginApprove(snap.ID) {
			return nil, errors.New("review: an approve of this pane is already running")
		}
		defer s.endApprove(snap.ID)
		return s.approveStack(ctx, snap, opt, p.PlanToken, parent)
	case "conflict_send":
		return s.conflictSend(ctx, snap)
	case "ci_send":
		return s.ciSend(ctx, snap, p.CheckID)
	case "merge_approve":
		// G3-2 (security-lead ledger 438): a merge is a human act. The web
		// server lets this op through only from the owner's own app door
		// (private, loopback, the per-launch secret); no ##review command,
		// MCP tool or agent API reaches it.
		if !s.beginApprove(snap.ID) {
			return nil, errors.New("review: an approve or merge of this pane is already running")
		}
		defer s.endApprove(snap.ID)
		return s.mergeApprove(ctx, snap, p)
	case "review_send":
		in, left, err := s.send(ctx, snap, "the web review panel", p.IDs)
		if err != nil {
			return nil, err
		}
		return map[string]any{"sent": in, "left": left}, nil
	}
	return nil, fmt.Errorf("unknown review write %q", op)
}

// webRead is read for the web door: a diff read also starts (or extends) the
// pane's diff_changed watch. The fingerprint is taken before the listing, so
// a change made while the list is built is told, not lost. ##review reads use
// read and start nothing: no panel is there to hear the event.
func (s *reviewService) webRead(ctx context.Context, op string, p reviewParams, snap *domain.PaneSnapshot) (any, error) {
	switch op {
	case "pr_status", "pr_conflicts", "merge_plan", "merge_records":
		return s.prRead(ctx, op, p, snap)
	case "review_stack":
		return s.stackView(snap)
	}
	var seed string
	if op == "diff_files" && s.watch != nil && snap != nil {
		if dir := reviewPaneDir(*snap); dir != "" {
			seed, _ = review.Fingerprint(ctx, dir)
		}
	}
	res, err := s.read(ctx, op, p, snap)
	if err == nil && s.watch != nil && (op == "diff_files" || op == "diff_file") {
		s.watch.Touch(snap.ID, seed, time.Now())
	}
	return res, err
}

// newReviewWatcher is the diff_changed watcher over panes found by find.
func newReviewWatcher(find func(paneID string) (domain.PaneSnapshot, bool)) *review.Watcher {
	return review.NewWatcher(func(ctx context.Context, paneID string) (string, error) {
		snap, ok := find(paneID)
		if !ok {
			return "", review.ErrPaneGone
		}
		dir := reviewPaneDir(snap)
		if dir == "" {
			return "", review.ErrNoWorktree
		}
		return review.Fingerprint(ctx, dir)
	}, reviewWatchLease, reviewWatchMaxWait)
}

// reviewSvc is the workspace's service, made on first use; the web server is
// handed the same one, so both doors share one store and its lock.
func (w *WorkspaceActor) reviewSvc() *reviewService {
	if w.review == nil {
		pub := w.pub
		w.review = &reviewService{
			store: review.NewStore(w.paneKV),
			watch: newReviewWatcher(func(id string) (domain.PaneSnapshot, bool) { return findWorkspacePane(pub, id) }),
			// The courier's doors: claude inbox socket, codex queue or the
			// rysh-native prompt inbox — never the PTY.
			deliver: func(ctx context.Context, paneID, text string) error {
				t, err := courier.SnapshotVia(pub, paneID)
				if err != nil {
					return err
				}
				r, err := courier.Plan(t, courier.IsSocket)
				if err != nil {
					return err
				}
				return courier.Dispatch(ctx, pub, r, t, text)
			},
			// The approve stamps are reserved keys (PM-1b): written through
			// the daemon's granted path, so the pane sink accepts them and a
			// bus client cannot.
			stampMeta: func(paneID, k, v string) {
				_ = sendPaneMetaAsDaemon(pub, paneID, k, v)
			},
			findPane:   func(id string) (domain.PaneSnapshot, bool) { return findWorkspacePane(pub, id) },
			listPanes:  func() []domain.PaneSnapshot { return workspacePanes(pub) },
			records:    review.NewRecords(w.paneKV),
			mergeRules: mergeRulesFor(w.cfg.RyshDir, w.cfg.Policy.OrgFile, &w.centralPolicySeen),
			shellRules: shellRulesFor(w.cfg.RyshDir, w.cfg.Policy.OrgFile, &w.centralPolicySeen),
		}
		svc := w.review
		svc.prWatch = review.NewWatcher(func(ctx context.Context, id string) (string, error) {
			snap, ok := findWorkspacePane(pub, id)
			if !ok {
				return "", review.ErrPaneGone
			}
			return svc.prFingerprint(ctx, &snap)
		}, reviewWatchLease, 0)
	}
	return w.review
}

// webReview is the closure injected into the web server (SetReview). It runs
// on the web server's goroutines: it finds the pane over the bus, never by
// reading workspace state.
func (w *WorkspaceActor) webReview() func(op string, data json.RawMessage) (any, string, string) {
	svc, pub := w.reviewSvc(), w.pub
	return func(op string, data json.RawMessage) (any, string, string) {
		if !reviewWSOps[op] {
			return nil, "unsupported", "the review door is read-only: " + op
		}
		var p reviewParams
		if json.Unmarshal(data, &p) != nil || strings.TrimSpace(p.PaneID) == "" {
			return nil, "bad_request", "pane_id is required"
		}
		snap, ok := findWorkspacePane(pub, p.PaneID)
		if !ok {
			return nil, review.Code(review.ErrPaneGone), "no such pane"
		}
		timeout := reviewTimeout
		if op == "review_approve" || op == "merge_approve" {
			timeout = reviewApproveTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		var res any
		var err error
		if reviewWSWrites[op] {
			res, err = svc.webWrite(ctx, op, p, &snap)
		} else {
			res, err = svc.webRead(ctx, op, p, &snap)
		}
		if err != nil {
			return nil, review.Code(err), err.Error()
		}
		return res, "", ""
	}
}

// wireWebReview hands the web server the review door and lets it hear that a
// pane's comments changed (its comments_changed event). Both web-server start
// paths call it.
func (w *WorkspaceActor) wireWebReview() {
	if w.webServer == nil {
		return
	}
	srv := w.webServer
	srv.SetReview(w.webReview())
	watch := timelineWatcher(w.pub) // row TL: same two start paths
	watch.SetNotify(srv.NotifyTimelineChanged)
	srv.SetTimeline(webTimeline(w.pub, watch))
	svc := w.reviewSvc()
	svc.store.SetOnChange(srv.NotifyCommentsChanged)
	svc.watch.SetNotify(srv.NotifyDiffChanged)
	svc.prWatch.SetNotify(srv.NotifyPRChanged)
	// One poller per workspace for the daemon's life; it does nothing while
	// no pane is under a lease.
	svc.runWatch.Do(func() {
		go svc.watch.Run(context.Background(), reviewWatchEvery)
		go svc.prWatch.Run(context.Background(), reviewPRWatchEvery)
	})
}

// handleReviewCommand implements ##review. originPane is the pane the command
// came from: the default target, and the one pane that may not write.
func (w *WorkspaceActor) handleReviewCommand(out *strings.Builder, originPane string, args []string) {
	usage := []string{
		"##review diff [--pane P] [--base REF] [--json]          what the pane's worktree changed against its base",
		"##review file <path> [--pane P] [--base REF] [--cursor N] [--json]  one file's hunks, a page at a time",
		"##review comment --pane P [--side old|new] <file>:<line>[-<end>] <text…>  attach a comment",
		"##review comments [--pane P] [--path F] [--all] [--json]  read the comments (open ones by default)",
		"##review resolve|reopen|delete --pane P <id>            change a comment",
		"##review send --pane P [<id>…]                          send the open comments (or these) to the pane's agent",
		"##review approve --pane P [--branch B] [--pr-base BASE | --parent PANE] [--draft] <title…>  show the plan; with --plan-token T: commit exactly it, push and open the PR (--parent: stack it on that pane's open PR)",
		"##review status [--pane P]                              the pane's last approve and its PR",
		"##review <sub> --task <id> …                            the same over a multi-repo task's worktrees (one review; <repo>:<file>:<line>)",
		reviewPRUsage,
	}
	if len(args) == 0 {
		ryshWriter(out).Usage(usage...)
		w.failRyshUsage("##review needs a subcommand")
		return
	}
	sub, rest := args[0], args[1:]
	if sub == "pr" {
		// Design 139: its own arguments (claude flags), not the review flags.
		w.handleReviewPR(out, originPane, rest)
		return
	}
	f, pos, err := parseReviewFlags(rest)
	if err != nil {
		fmt.Fprintf(out, "\n[review] %v\n", err)
		w.failRyshUsage("##review %s: %v", sub, err)
		return
	}
	if f.task != "" {
		if f.pane != "" {
			fmt.Fprintf(out, "\n[review] name a pane or a task, not both\n")
			w.failRyshUsage("##review %s: --pane and --task together", sub)
			return
		}
		w.handleTaskReview(out, originPane, sub, f, pos)
		return
	}
	target := originPane
	if f.pane != "" {
		target = w.resolvePaneID(f.pane)
		if target == "" {
			fmt.Fprintf(out, "\n[review] no pane %q\n", f.pane)
			w.failRysh("##review: no pane %q", f.pane)
			return
		}
	}
	snap := w.paneSnapshotByID(target)
	svc := w.reviewSvc()
	ctx, cancel := context.WithTimeout(context.Background(), reviewTimeout)
	defer cancel()
	fail := func(err error) {
		fmt.Fprintf(out, "\n[review] %s: %v\n", review.Code(err), err)
		w.failRysh("##review %s: %v", sub, err)
	}

	switch sub {
	case "diff":
		res, err := svc.read(ctx, "diff_files", reviewParams{PaneID: target, Base: f.base}, snap)
		if err != nil {
			fail(err)
			return
		}
		l := res.(review.FileList)
		if f.json {
			writeJSONLine(out, l)
			return
		}
		fmt.Fprint(out, reviewHeaderLine(l))
		for _, fe := range l.Files {
			fmt.Fprint(out, reviewFileLine(fe))
		}
		defer fmt.Fprintf(out, "[review] to approve: ##review approve --pane %s <title> shows the plan, then run it with --plan-token\n", shortID(target))
		if l.Truncated {
			fmt.Fprintf(out, "  … %d more file(s) not listed\n", l.Omitted)
		}
	case "file":
		if len(pos) != 1 {
			ryshWriter(out).UsageLine(usage[1])
			w.failRyshUsage("##review file needs one path")
			return
		}
		res, err := svc.read(ctx, "diff_file", reviewParams{PaneID: target, Base: f.base, Path: pos[0], Cursor: f.cursor}, snap)
		if err != nil {
			fail(err)
			return
		}
		d := res.(review.FileDiff)
		if f.json {
			writeJSONLine(out, d)
			return
		}
		switch {
		case d.Binary:
			fmt.Fprintf(out, "\n[review] %s: binary file\n", d.Path)
			return
		case d.TooLarge:
			fmt.Fprintf(out, "\n[review] %s: too large to show\n", d.Path)
			return
		}
		fmt.Fprintf(out, "\n[review] %s\n", d.Path)
		for _, h := range d.Hunks {
			fmt.Fprintf(out, "%s\n", h.Header)
			for _, ln := range h.Lines {
				fmt.Fprintf(out, "%s%s\n", ln.K, ln.T)
			}
		}
		if d.NextCursor > 0 {
			fmt.Fprintf(out, "[review] more: ##review file %s --cursor %d\n", d.Path, d.NextCursor)
		}
	case "comments":
		res, err := svc.read(ctx, "comment_list", reviewParams{PaneID: target, Path: f.path}, snap)
		if err != nil {
			fail(err)
			return
		}
		cs := res.([]review.Comment)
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
			fmt.Fprintf(out, "\n[review] no comments\n")
			return
		}
		fmt.Fprintf(out, "\n[review] %d comment(s)\n", len(cs))
		for _, c := range cs {
			fmt.Fprint(out, reviewCommentLine(c))
		}
	case "status":
		if snap == nil {
			fail(review.ErrPaneGone)
			return
		}
		st := snap.Meta[reviewMetaApproveState]
		if st == "" {
			fmt.Fprintf(out, "\n[review] pane %s: no approve yet\n", shortID(target))
			return
		}
		fmt.Fprintf(out, "\n[review] pane %s approve: %s — %s\n", shortID(target), st, snap.Meta[reviewMetaApproveDetail])
	case "comment", "resolve", "reopen", "delete", "send", "approve":
		if target == originPane {
			// The agent under review reads its review; it does not write it.
			fmt.Fprintf(out, "\n[review] a pane cannot write comments on its own review — run this from another pane with --pane %s\n", shortID(target))
			w.failRysh("##review %s: a pane cannot write its own review", sub)
			return
		}
		if snap == nil {
			fail(review.ErrPaneGone)
			return
		}
		if sub == "approve" {
			title := strings.TrimSpace(strings.Join(pos, " "))
			if title == "" {
				ryshWriter(out).UsageLine(usage[6])
				w.failRyshUsage("##review approve needs a PR title")
				return
			}
			opt := review.ApproveOptions{Title: title, Branch: f.branch, Base: f.prBase, Draft: f.draft}
			parent, err := svc.withParent(snap, f.parent, &opt, func(ref string) (domain.PaneSnapshot, bool) {
				if ps := w.paneSnapshotByID(w.resolvePaneID(ref)); ps != nil {
					return *ps, true
				}
				return domain.PaneSnapshot{}, false
			})
			if err != nil {
				fail(err)
				return
			}
			if f.planToken == "" {
				// No action without a confirmed plan: show it.
				pl, err := svc.plan(ctx, snap, opt)
				if err != nil {
					fail(err)
					return
				}
				dir, src := reviewPaneDirSource(*snap)
				stackLine, parentFlag := "", ""
				if pl.ParentPR > 0 {
					stackLine = fmt.Sprintf("  stack    on PR #%d of pane %s\n", pl.ParentPR, shortID(parent))
					parentFlag = " --parent " + parent
				}
				fmt.Fprintf(out, "\n[review] approve plan for pane %s (nothing done yet):\n  dir      %s (from %s)\n  commit   %d changed file(s), %d untracked, on top of %s\n  push     %s -> branch %s\n  PR       %s: %s -> %s\n  plan_token %s\n%s[review] to do exactly this: ##review approve --pane %s%s --plan-token %s %s\n",
					shortID(target), review.Printable(dir), src, pl.Files, pl.Untracked, shortSHA(pl.Head), review.Printable(pl.PushURL), review.Printable(pl.Branch),
					review.Printable(pl.Repo), review.Printable(pl.Branch), review.Printable(pl.Base), pl.Token, stackLine, shortID(target), parentFlag, pl.Token, review.Printable(title))
				return
			}
			if err := svc.approveAsyncStack(snap, opt, f.planToken, parent, nil); err != nil {
				fail(err)
				return
			}
			dir, src := reviewPaneDirSource(*snap)
			fmt.Fprintf(out, "\n[review] approving pane %s in %s (dir from %s): commit, push, open the PR — see ##review status --pane %s\n",
				shortID(target), review.Printable(dir), src, shortID(target))
			return
		}
		if sub == "send" {
			in, left, err := svc.send(ctx, snap, w.reviewAuthor(originPane).Name, pos)
			if err != nil {
				fail(err)
				return
			}
			fmt.Fprintf(out, "\n[review] sent %d comment(s) to pane %s's agent", len(in), shortID(target))
			if len(left) > 0 {
				fmt.Fprintf(out, "; %d left over the message cap: run ##review send --pane %s again", len(left), shortID(target))
			}
			fmt.Fprintln(out)
			return
		}
		if sub != "comment" {
			if len(pos) != 1 {
				ryshWriter(out).UsageLine(usage[4])
				w.failRyshUsage("##review %s needs one comment id", sub)
				return
			}
			var err error
			switch sub {
			case "resolve":
				err = svc.store.SetStateBy(target, pos[0], "resolved", reviewVia(originPane))
			case "reopen":
				err = svc.store.SetStateBy(target, pos[0], "open", reviewVia(originPane))
			default:
				err = svc.store.Delete(target, pos[0])
			}
			if err != nil {
				fail(err)
				return
			}
			fmt.Fprintf(out, "\n[review] comment %s: %sd\n", pos[0], strings.TrimSuffix(sub, "e"))
			return
		}
		if len(pos) < 2 {
			ryshWriter(out).UsageLine(usage[2])
			w.failRyshUsage("##review comment needs <file>:<line> and text")
			return
		}
		file, line, end, err := review.ParseLocation(pos[0])
		if err != nil {
			fail(err)
			return
		}
		c, err := svc.addComment(ctx, snap, review.Comment{
			Path: file, Line: line, EndLine: end, Side: f.side, Body: strings.Join(pos[1:], " "),
			Author: w.reviewAuthor(originPane),
			Via:    reviewVia(originPane),
		})
		if err != nil {
			fail(err)
			return
		}
		if f.json {
			writeJSONLine(out, c)
			return
		}
		fmt.Fprintf(out, "\n[review] comment %s on %s:%d added to pane %s's review (not sent yet: ##review send)\n", c.ID[:8], c.Path, c.Line, shortID(target))
	default:
		ryshWriter(out).Unknown("review", sub, usage...)
		w.failRyshUsage("unknown subcommand for ##review: %q", sub)
	}
}

// reviewAuthor names who is commenting: an agent pane is "agent", anything
// else "user"; the name is the pane's given-name, else its title.
func (w *WorkspaceActor) reviewAuthor(originPane string) review.Author {
	a := review.Author{Kind: "user", Name: "rysh"}
	snap := w.paneSnapshotByID(originPane)
	if snap == nil {
		return a
	}
	a.Name = firstNonEmpty(snap.GivenName, snap.Title, a.Name)
	if strings.TrimSpace(snap.Meta[metaAgentNative]) != "" || isClaudeProgram(snap.Program) {
		a.Kind = "agent"
	}
	return a
}

type reviewFlags struct {
	pane, base, path, side    string
	branch, prBase, planToken string
	task                      string // G8: a multi-repo task's review
	parent                    string // STACKED-PR: the pane whose review this PR stacks on
	cursor                    int
	json, all, draft          bool
}

func parseReviewFlags(args []string) (reviewFlags, []string, error) {
	f := reviewFlags{side: "new"}
	var pos []string
	val := func(i int, name string) (string, error) {
		if i+1 >= len(args) {
			return "", fmt.Errorf("%s needs a value", name)
		}
		return args[i+1], nil
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		var err error
		switch a {
		case "--pane":
			f.pane, err = val(i, a)
			i++
		case "--task":
			f.task, err = val(i, a)
			i++
		case "--base":
			f.base, err = val(i, a)
			i++
		case "--path":
			f.path, err = val(i, a)
			i++
		case "--side":
			f.side, err = val(i, a)
			i++
		case "--cursor":
			var v string
			if v, err = val(i, a); err == nil {
				f.cursor, err = strconv.Atoi(v)
			}
			i++
		case "--branch":
			f.branch, err = val(i, a)
			i++
		case "--pr-base":
			f.prBase, err = val(i, a)
			i++
		case "--parent":
			f.parent, err = val(i, a)
			i++
		case "--draft":
			f.draft = true
		case "--plan-token":
			f.planToken, err = val(i, a)
			i++
		case "--json":
			f.json = true
		case "--all":
			f.all = true
		default:
			if len(pos) == 0 && strings.HasPrefix(a, "--") {
				return f, nil, fmt.Errorf("unknown flag %s", a)
			}
			pos = append(pos, a)
		}
		if err != nil {
			return f, nil, err
		}
	}
	if f.side != "old" && f.side != "new" {
		return f, nil, errors.New("--side must be old or new")
	}
	return f, pos, nil
}

// reviewHeaderLine, reviewFileLine and reviewCommentLine are what ##review
// prints to a terminal. Every field is passed through review.Printable: a
// file name, a repo name or a comment can hold an escape sequence (OSC 52
// writes the reader's clipboard), and none may reach the terminal
// (second-reader review 2).
func reviewHeaderLine(l review.FileList) string {
	dirty := ""
	if l.Head.Dirty {
		dirty = " + uncommitted"
	}
	src := ""
	if l.DirSource != "" {
		src = ", dir from " + review.Printable(l.DirSource)
	}
	return fmt.Sprintf("\n[review] %s: %s (%s, %s) -> %s%s, %d file(s)%s\n", review.Printable(l.Repo), review.Printable(l.Base.Ref),
		review.Printable(l.Base.Source), shortSHA(l.Base.SHA), shortSHA(l.Head.SHA), dirty, len(l.Files)+l.Omitted, src)
}

func reviewFileLine(fe review.FileEntry) string {
	name := review.Printable(fe.Path)
	if fe.OldPath != "" {
		name = review.Printable(fe.OldPath) + " -> " + name
	}
	counts := fmt.Sprintf("+%d -%d", fe.Additions, fe.Deletions)
	if fe.Binary {
		counts = "binary"
	}
	return fmt.Sprintf("  %s %-12s %s\n", review.Printable(fe.Status), counts, name)
}

func reviewCommentLine(c review.Comment) string {
	loc := strconv.Itoa(c.Line)
	if c.EndLine > 0 {
		loc += "-" + strconv.Itoa(c.EndLine)
	}
	flag := ""
	if c.Outdated {
		flag = " (outdated)"
	}
	id := c.ID
	if len(id) > 8 {
		id = id[:8]
	}
	prov := ""
	if c.Via != "" {
		prov = " via " + review.Printable(c.Via)
	}
	if c.StateBy != "" {
		prov += "; " + review.Printable(c.State) + " by " + review.Printable(c.StateBy)
	}
	lines := strings.Split(strings.ReplaceAll(c.Body, "\r\n", "\n"), "\n")
	for i := range lines {
		lines[i] = review.Printable(lines[i])
	}
	return fmt.Sprintf("  [%s] %s %s:%s (%s) %s/%s%s%s: %s\n", review.Printable(id), review.Printable(c.State), review.Printable(c.Path), loc,
		review.Printable(c.Side), review.Printable(c.Author.Kind), review.Printable(c.Author.Name), flag, prov, strings.Join(lines, "\n      "))
}

// reviewVia is the provenance a ##review write records: the door and the pane
// the command named as its origin. Inside one session a pane's identity is
// self-asserted (rysh exec --pane-id, RYSH_PANE), so this is a record for the
// human reading the review, not an authentication; the own-review refusal
// guards against accidents, not against a hostile agent, which already holds
// the user's shell (second-reader review 1).
func reviewVia(originPane string) string {
	if originPane == "" {
		return "##review"
	}
	return "##review from pane " + shortID(originPane)
}
