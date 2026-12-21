// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/review"
)

// STACKED-PR (sprint 0.2.27, desktop): approve can stack a pane's PR on
// another pane's open review. The parent is named by pane id; its branch,
// repo and PR number come from the stamps the daemon wrote when the parent's
// own approve opened its PR (reserved review.approve.* keys, so no agent can
// fake a parent), never from what the caller says. The child is stamped with
// its parent pane.
func TestReviewApproveWithParentPaneStampsStackLink(t *testing.T) {
	dir := reviewRepo(t)
	child := domain.PaneSnapshot{ID: "pane-c", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "main"}}
	parent := domain.PaneSnapshot{ID: "pane-p", Meta: map[string]string{
		reviewMetaPRURL:    "https://github.com/acme/widgets/pull/5",
		reviewMetaPRNumber: "5",
		reviewMetaBranch:   "feat-parent",
		reviewMetaRepo:     "acme/widgets",
	}}
	bare := domain.PaneSnapshot{ID: "pane-np", Meta: map[string]string{reviewMetaBranch: "feat-x", reviewMetaRepo: "acme/widgets"}}
	panes := map[string]domain.PaneSnapshot{"pane-p": parent, "pane-np": bare, "pane-c": child}
	var gotOpt, gotPlanOpt review.ApproveOptions
	calls := 0
	stamped := map[string]string{}
	svc := &reviewService{
		store: review.NewStore(newPaneMetaMemKV()),
		approveFn: func(_ context.Context, _ string, _ review.Base, o review.ApproveOptions, _ string) (review.ApproveResult, error) {
			gotOpt = o
			calls++
			return review.ApproveResult{Branch: "feat-child", Base: "feat-parent", Repo: "acme/widgets", ParentPR: 5, PR: review.PR{Number: 6, URL: "https://github.com/acme/widgets/pull/6"}}, nil
		},
		planFn: func(_ context.Context, _ string, _ review.Base, o review.ApproveOptions) (review.ApprovePlan, error) {
			gotPlanOpt = o
			return review.ApprovePlan{Base: "feat-parent", ParentPR: 5}, nil
		},
		findPane:  func(id string) (domain.PaneSnapshot, bool) { s, ok := panes[id]; return s, ok },
		stampMeta: func(pane, k, v string) { stamped[pane+" "+k] = v },
	}
	ctx := context.Background()
	want := review.ParentReview{Repo: "acme/widgets", Branch: "feat-parent", PR: 5}

	if _, err := svc.webWrite(ctx, "review_plan", reviewParams{PaneID: "pane-c", Title: "T", ParentPane: "pane-p"}, &child); err != nil {
		t.Fatal(err)
	}
	if gotPlanOpt.Parent == nil || *gotPlanOpt.Parent != want {
		t.Errorf("review_plan parent = %+v, want %+v", gotPlanOpt.Parent, want)
	}
	if _, err := svc.webWrite(ctx, "review_approve", reviewParams{PaneID: "pane-c", Title: "T", ParentPane: "pane-p", PlanToken: "tok"}, &child); err != nil {
		t.Fatal(err)
	}
	if gotOpt.Parent == nil || *gotOpt.Parent != want {
		t.Errorf("review_approve parent = %+v, want %+v", gotOpt.Parent, want)
	}
	for k, v := range map[string]string{
		reviewMetaParentPane: "pane-p",
		reviewMetaBranch:     "feat-child",
		reviewMetaRepo:       "acme/widgets",
		reviewMetaPRNumber:   "6",
	} {
		if stamped["pane-c "+k] != v {
			t.Errorf("child stamp %s = %q, want %q (all: %v)", k, stamped["pane-c "+k], v, stamped)
		}
	}

	// Refused before any approve runs: an unknown parent, a parent with no
	// PR of its own, and the pane as its own parent.
	for _, c := range []struct{ parent, want string }{
		{"pane-gone", "parent"},
		{"pane-np", "no open PR"},
		{"pane-c", "own parent"},
	} {
		calls = 0
		_, err := svc.webWrite(ctx, "review_approve", reviewParams{PaneID: "pane-c", Title: "T", ParentPane: c.parent, PlanToken: "tok"}, &child)
		if err == nil || !strings.Contains(err.Error(), c.want) || calls != 0 {
			t.Errorf("parent %s: err = %v (calls %d), want a refusal naming %q", c.parent, err, calls, c.want)
		}
	}

	// The stack keys are the daemon's: no agent may write them.
	for _, k := range []string{reviewMetaPRNumber, reviewMetaBranch, reviewMetaRepo, reviewMetaParentPane} {
		if metaKeyReserved(k) == "" {
			t.Errorf("meta key %s is not reserved", k)
		}
	}

	f, _, err := parseReviewFlags([]string{"--pane", "pane-c", "--parent", "pane-p", "Ship"})
	if err != nil || f.parent != "pane-p" {
		t.Errorf("--parent parsed as %q (err %v)", f.parent, err)
	}
}

// fakeRetargeter stands in for GitHub in the daemon's re-target step.
type fakeRetargeter struct {
	repo  string
	calls []string
	fail  map[int]error
}

func (f *fakeRetargeter) Repo() string { return f.repo }

func (f *fakeRetargeter) RetargetChild(_ context.Context, child, parent int, parentBranch string) (review.RetargetResult, error) {
	f.calls = append(f.calls, fmt.Sprintf("%d<-%d %s", child, parent, parentBranch))
	if err := f.fail[child]; err != nil {
		return review.RetargetResult{}, err
	}
	return review.RetargetResult{Child: child, From: parentBranch, To: "main", Changed: true}, nil
}

// STACKED-PR step 2: after the parent pane's PR merges through the panel,
// each pane stacked on it (its review.approve.parent_pane stamp) has its PR
// re-targeted, and the outcome is stamped on that pane. A moved child is no
// longer stacked; a refused one keeps its parent link and says why. Panes on
// another parent, or another repository, are not touched on GitHub.
func TestParentMergeRetargetsChildPanes(t *testing.T) {
	parent := domain.PaneSnapshot{ID: "pane-p", Meta: map[string]string{reviewMetaPRNumber: "7", reviewMetaBranch: "feat-parent", reviewMetaRepo: "acme/widgets"}}
	stacked := func(id, pr, parentID, repo string) domain.PaneSnapshot {
		return domain.PaneSnapshot{ID: id, Meta: map[string]string{reviewMetaPRNumber: pr, reviewMetaParentPane: parentID, reviewMetaRepo: repo, reviewMetaBranch: "feat-" + id}}
	}
	panes := []domain.PaneSnapshot{
		parent,
		stacked("pane-c1", "8", "pane-p", "acme/widgets"),
		stacked("pane-c2", "9", "pane-other", "acme/widgets"),
		stacked("pane-c3", "10", "pane-p", "acme/other"),
		stacked("pane-c4", "11", "pane-p", "acme/widgets"),
	}
	stamped := map[string]string{}
	svc := &reviewService{
		listPanes: func() []domain.PaneSnapshot { return panes },
		stampMeta: func(pane, k, v string) { stamped[pane+" "+k] = v },
	}
	gh := &fakeRetargeter{repo: "acme/widgets", fail: map[int]error{11: errors.New("review: GitHub 422: base was force-pushed")}}
	svc.retargetChildren(context.Background(), gh, &parent, 7)

	if strings.Join(gh.calls, ",") != "8<-7 feat-parent,11<-7 feat-parent" {
		t.Errorf("re-target calls = %v", gh.calls)
	}
	if v, ok := stamped["pane-c1 "+reviewMetaParentPane]; !ok || v != "" {
		t.Errorf("moved child keeps its parent link: %q (set %v)", v, ok)
	}
	if d := stamped["pane-c1 "+reviewMetaStack]; !strings.Contains(d, "#8") || !strings.Contains(d, "main") {
		t.Errorf("moved child stack line = %q", d)
	}
	if _, ok := stamped["pane-c4 "+reviewMetaParentPane]; ok {
		t.Error("a refused child lost its parent link")
	}
	if d := stamped["pane-c4 "+reviewMetaStack]; !strings.Contains(d, "force-pushed") {
		t.Errorf("refused child stack line = %q", d)
	}
	if d := stamped["pane-c3 "+reviewMetaStack]; !strings.Contains(d, "another repository") {
		t.Errorf("other-repo child stack line = %q", d)
	}
	for k := range stamped {
		if strings.HasPrefix(k, "pane-c2 ") || strings.HasPrefix(k, "pane-p ") {
			t.Errorf("stamped %s", k)
		}
	}
	if metaKeyReserved(reviewMetaStack) == "" {
		t.Error("the stack line is not reserved")
	}
}

// STACKED-PR step 3 (the panel's stack view): review_stack is a read that
// lists the open reviews this pane can stack on (another pane with an open
// PR stamp: not itself, not merged, not stacked under it, so no cycle), the
// pane it is stacked on, the panes stacked on it, and its last stack line.
func TestReviewStackViewListsOpenReviews(t *testing.T) {
	pr := func(id, name, n, parentID string) domain.PaneSnapshot {
		return domain.PaneSnapshot{ID: id, GivenName: name, Meta: map[string]string{
			reviewMetaPRNumber: n, reviewMetaBranch: "feat-" + id, reviewMetaRepo: "acme/widgets", reviewMetaParentPane: parentID,
		}}
	}
	self := pr("pane-c", "child", "8", "pane-p")
	self.Meta[reviewMetaStack] = "parent PR #5 merged; PR #8 re-targeted from feat-x to feat-pane-p"
	merged := pr("pane-m", "old", "6", "")
	merged.Meta[reviewMetaMergeState] = "done"
	panes := []domain.PaneSnapshot{
		self,
		pr("pane-p", "api", "7", ""),
		pr("pane-g", "grandchild", "9", "pane-c"),
		pr("pane-gg", "deeper", "10", "pane-g"),
		merged,
		{ID: "pane-n", Meta: map[string]string{}},
		pr("pane-o", "other", "4", ""),
	}
	svc := &reviewService{listPanes: func() []domain.PaneSnapshot { return panes }}
	res, err := svc.webRead(context.Background(), "review_stack", reviewParams{PaneID: "pane-c"}, &self)
	if err != nil {
		t.Fatal(err)
	}
	v, ok := res.(reviewStackView)
	if !ok {
		t.Fatalf("review_stack answered %T", res)
	}
	ids := func(es []reviewStackEntry) string {
		var s []string
		for _, e := range es {
			s = append(s, fmt.Sprintf("%s#%d", e.PaneID, e.PR))
		}
		return strings.Join(s, ",")
	}
	if got := ids(v.Candidates); got != "pane-o#4,pane-p#7" {
		t.Errorf("candidates = %s, want pane-o#4,pane-p#7 (by PR number; no self, merged, no-PR or stacked-under panes)", got)
	}
	if v.Parent == nil || v.Parent.PaneID != "pane-p" || v.Parent.Name != "api" || v.Parent.Branch != "feat-pane-p" {
		t.Errorf("parent = %+v", v.Parent)
	}
	if got := ids(v.Children); got != "pane-g#9" {
		t.Errorf("children = %s, want pane-g#9", got)
	}
	if !strings.Contains(v.Line, "re-targeted") {
		t.Errorf("stack line = %q", v.Line)
	}
	if !reviewWSOps["review_stack"] || reviewWSWrites["review_stack"] {
		t.Error("review_stack must be a web read, not a write")
	}
}

// STACKED-PR N-1 (security-lead-rysh-code 15814): a mirror tab's panes carry
// meta from a remote daemon, so their review.approve.* stamps were never
// written by this daemon. No mirror pane is a parent to stack on, a child to
// re-target, or an entry of the stack view.
func TestStackIgnoresMirrorPanes(t *testing.T) {
	stamps := func(n, parentID string) map[string]string {
		return map[string]string{reviewMetaPRNumber: n, reviewMetaBranch: "feat-" + n, reviewMetaRepo: "acme/widgets", reviewMetaParentPane: parentID}
	}
	const mp, mc = "mirror:share-1:pane-p", "mirror:share-1:pane-c9"
	child := domain.PaneSnapshot{ID: "pane-c", Meta: map[string]string{metaAgentCwd: t.TempDir(), reviewMetaBase: "main"}}
	parent := domain.PaneSnapshot{ID: "pane-p", Meta: stamps("7", "")}
	panes := []domain.PaneSnapshot{
		child, parent,
		{ID: mp, Meta: stamps("5", "")},
		{ID: mc, Meta: stamps("12", "pane-p")},
		{ID: "mirror-pending:share-2", Meta: stamps("13", "pane-c")},
	}
	byID := map[string]domain.PaneSnapshot{}
	for _, p := range panes {
		byID[p.ID] = p
	}
	planned := 0
	svc := &reviewService{
		store:     review.NewStore(newPaneMetaMemKV()),
		listPanes: func() []domain.PaneSnapshot { return panes },
		findPane:  func(id string) (domain.PaneSnapshot, bool) { p, ok := byID[id]; return p, ok },
		planFn: func(context.Context, string, review.Base, review.ApproveOptions) (review.ApprovePlan, error) {
			planned++
			return review.ApprovePlan{}, nil
		},
		stampMeta: func(string, string, string) {},
	}
	_, err := svc.webWrite(context.Background(), "review_plan", reviewParams{PaneID: "pane-c", Title: "T", ParentPane: mp}, &child)
	if err == nil || !strings.Contains(err.Error(), "mirror") || planned != 0 {
		t.Errorf("a mirror pane was taken as the parent review: err %v, plans %d", err, planned)
	}

	gh := &fakeRetargeter{repo: "acme/widgets"}
	svc.retargetChildren(context.Background(), gh, &parent, 7)
	if len(gh.calls) != 0 {
		t.Errorf("a mirror child was re-targeted: %v", gh.calls)
	}

	v, err := svc.stackView(&child)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range append(append([]reviewStackEntry{}, v.Candidates...), v.Children...) {
		if strings.HasPrefix(e.PaneID, "mirror") {
			t.Errorf("the stack view lists mirror pane %s", e.PaneID)
		}
	}
	if !isMirrorReviewPane(mp) || !isMirrorReviewPane("mirror-pending:share-2") || isMirrorReviewPane("pane-p") {
		t.Error("isMirrorReviewPane does not tell mirror panes from local ones")
	}
}
