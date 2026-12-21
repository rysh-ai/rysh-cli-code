// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/review"
)

// STACKED-PR step 2: when a pane's PR merges through the review panel, every
// pane stacked on it has its PR moved from the parent's branch to the
// parent's own base. The outcome is one line on the child pane
// (review.approve.stack, reserved like every review.approve.* key).
const reviewMetaStack = "review.approve.stack"

// stackRetargeter is the GitHub side of a re-target (*review.GitHub; a fake
// in tests).
type stackRetargeter interface {
	Repo() string
	RetargetChild(ctx context.Context, child, parent int, parentBranch string) (review.RetargetResult, error)
}

// retargetChildren re-targets the PR of every pane whose parent_pane stamp
// is parent. A moved child is no longer stacked (its link is cleared); a
// refused one keeps the link and says why. Only the parent's repository is
// written to.
func (s *reviewService) retargetChildren(ctx context.Context, gh stackRetargeter, parent *domain.PaneSnapshot, parentPR int) {
	if s.listPanes == nil || parent == nil || parentPR <= 0 {
		return
	}
	for _, c := range s.listPanes() {
		if c.ID == parent.ID || isMirrorReviewPane(c.ID) || c.Meta[reviewMetaParentPane] != parent.ID {
			continue
		}
		n, err := strconv.Atoi(c.Meta[reviewMetaPRNumber])
		if err != nil || n <= 0 {
			continue
		}
		if !strings.EqualFold(c.Meta[reviewMetaRepo], gh.Repo()) {
			s.stamp(c.ID, reviewMetaStack, fmt.Sprintf("parent PR #%d merged; PR #%d is on another repository, not re-targeted", parentPR, n))
			continue
		}
		r, err := gh.RetargetChild(ctx, n, parentPR, parent.Meta[reviewMetaBranch])
		if err != nil {
			s.stamp(c.ID, reviewMetaStack, clipDetail(fmt.Sprintf("parent PR #%d merged; PR #%d not re-targeted: %v", parentPR, n, err)))
			slog.Info("review: stacked PR not re-targeted", "pane_id", c.ID, "pr", n, "parent_pr", parentPR, "code", review.Code(err))
			continue
		}
		line := fmt.Sprintf("parent PR #%d merged; PR #%d now targets %s", parentPR, n, review.Printable(r.To))
		if r.Changed {
			line = fmt.Sprintf("parent PR #%d merged; PR #%d re-targeted from %s to %s", parentPR, n, review.Printable(r.From), review.Printable(r.To))
		}
		s.stamp(c.ID, reviewMetaParentPane, "")
		s.stamp(c.ID, reviewMetaStack, line)
	}
}

// workspacePanes is every pane of the workspace, read over the bus (the web
// door's goroutines; never from the workspace actor itself).
func workspacePanes(pub *msg.NATSPublisher) []domain.PaneSnapshot {
	reply, err := pub.Request(msg.T("ws", "snapshot"), &msg.MsgGetWorkspaceSnapshot{}, 2*time.Second)
	if err != nil {
		return nil
	}
	snapReply, ok := reply.(*msg.MsgWorkspaceSnapshotReply)
	if !ok {
		return nil
	}
	var out []domain.PaneSnapshot
	for p := range domain.PanesInWorkspace(&snapReply.Snapshot) {
		out = append(out, *p)
	}
	return out
}

// reviewStackEntry is one review in the stack view.
type reviewStackEntry struct {
	PaneID string `json:"pane_id"`
	Name   string `json:"name,omitempty"`
	PR     int    `json:"pr"`
	Branch string `json:"branch"`
	Repo   string `json:"repo"`
}

// reviewStackView is review_stack's answer: the open reviews this pane can
// stack on, the one it is stacked on, the ones stacked on it, and its last
// stack line.
type reviewStackView struct {
	Candidates []reviewStackEntry `json:"candidates"`
	Parent     *reviewStackEntry  `json:"parent,omitempty"`
	Children   []reviewStackEntry `json:"children"`
	Line       string             `json:"line,omitempty"`
}

// stackEntry is p as a stack entry; false when p has no open PR stamp.
func stackEntry(p domain.PaneSnapshot) (reviewStackEntry, bool) {
	n, err := strconv.Atoi(p.Meta[reviewMetaPRNumber])
	if err != nil || n <= 0 || p.Meta[reviewMetaBranch] == "" || p.Meta[reviewMetaRepo] == "" || p.Meta[reviewMetaMergeState] == "done" {
		return reviewStackEntry{}, false
	}
	name := p.GivenName
	if name == "" {
		name = p.Title
	}
	return reviewStackEntry{PaneID: p.ID, Name: review.Printable(name), PR: n, Branch: review.Printable(p.Meta[reviewMetaBranch]), Repo: review.Printable(p.Meta[reviewMetaRepo])}, true
}

// stackView builds review_stack for snap from the daemon's stamps only.
func (s *reviewService) stackView(snap *domain.PaneSnapshot) (reviewStackView, error) {
	if snap == nil {
		return reviewStackView{}, review.ErrPaneGone
	}
	v := reviewStackView{Candidates: []reviewStackEntry{}, Children: []reviewStackEntry{}, Line: review.Printable(snap.Meta[reviewMetaStack])}
	if s.listPanes == nil {
		return v, nil
	}
	panes := s.listPanes()
	parentOf := map[string]string{}
	for _, p := range panes {
		if !isMirrorReviewPane(p.ID) {
			parentOf[p.ID] = p.Meta[reviewMetaParentPane]
		}
	}
	// under is true when snap is p or one of p's ancestors (bounded walk).
	under := func(id string) bool {
		for i := 0; id != "" && i < 32; i++ {
			if id == snap.ID {
				return true
			}
			id = parentOf[id]
		}
		return false
	}
	for _, p := range panes {
		e, ok := stackEntry(p)
		if !ok || isMirrorReviewPane(p.ID) {
			continue
		}
		if p.ID == snap.Meta[reviewMetaParentPane] {
			pe := e
			v.Parent = &pe
		}
		if p.ID != snap.ID && p.Meta[reviewMetaParentPane] == snap.ID {
			v.Children = append(v.Children, e)
		}
		if !under(p.ID) {
			v.Candidates = append(v.Candidates, e)
		}
	}
	sort.Slice(v.Candidates, func(i, j int) bool { return v.Candidates[i].PR < v.Candidates[j].PR })
	sort.Slice(v.Children, func(i, j int) bool { return v.Children[i].PR < v.Children[j].PR })
	return v, nil
}

// isMirrorReviewPane reports whether id is a mirror of another machine's pane
// ("mirror:..." or "mirror-pending:..."). Its meta comes from the remote
// daemon, so its review.approve.* stamps were never written here: no mirror
// pane is a parent, a re-targeted child or a stack entry (security-lead 15814).
func isMirrorReviewPane(id string) bool {
	return strings.HasPrefix(id, "mirror")
}
