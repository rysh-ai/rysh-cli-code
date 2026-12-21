// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// STACKED-PR (sprint 0.2.27 row, desktop): a review can be opened on top of
// another open review. Its PR's base is the parent's branch, the plan token
// covers that choice, and the PR body names the parent PR. A parent on
// another repository, a parent that is the branch itself, a parent with no PR,
// or a --pr-base that disagrees with the parent is refused before anything is
// committed, pushed or opened.

func TestApproveWithParentReviewSetsBase(t *testing.T) {
	dir, _, base, gh := plannedRepo(t)
	ctx := context.Background()
	plain, err := PlanApprove(ctx, dir, base, ApproveOptions{Title: "child"})
	if err != nil {
		t.Fatal(err)
	}
	opt := ApproveOptions{Title: "child", Body: "B", Parent: &ParentReview{Repo: "acme/widgets", Branch: "feat-parent", PR: 5}}
	pl, err := PlanApprove(ctx, dir, base, opt)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Base != "feat-parent" || pl.ParentPR != 5 {
		t.Errorf("plan on a parent review: base %q parent PR %d, want feat-parent and 5", pl.Base, pl.ParentPR)
	}
	if pl.Token == plain.Token {
		t.Error("the plan token does not cover the parent choice")
	}
	res, err := Approve(ctx, dir, base, opt, pl.Token)
	if err != nil {
		t.Fatal(err)
	}
	if res.Base != "feat-parent" || res.ParentPR != 5 {
		t.Errorf("result base %q parent PR %d", res.Base, res.ParentPR)
	}
	if len(gh.reqs) != 1 {
		t.Fatalf("PR requests = %d, want 1", len(gh.reqs))
	}
	if r := gh.reqs[0]; r.Base != "feat-parent" || !strings.HasPrefix(r.Body, "B") || !strings.HasSuffix(r.Body, "Stacked on #5.") {
		t.Errorf("PR request = %+v, want base feat-parent and a body ending with the parent PR", r)
	}
}

func TestApproveWithParentReviewRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		opt  ApproveOptions
		want string
	}{
		{"other repo", ApproveOptions{Parent: &ParentReview{Repo: "acme/other", Branch: "feat-parent", PR: 5}}, "another repository"},
		{"base disagrees", ApproveOptions{Base: "main", Parent: &ParentReview{Repo: "acme/widgets", Branch: "feat-parent", PR: 5}}, "parent"},
		{"parent is the branch", ApproveOptions{Parent: &ParentReview{Repo: "acme/widgets", Branch: "agent", PR: 5}}, "PR base"},
		{"no PR", ApproveOptions{Parent: &ParentReview{Repo: "acme/widgets", Branch: "feat-parent"}}, "pull request"},
		{"bad branch", ApproveOptions{Parent: &ParentReview{Repo: "acme/widgets", Branch: "feat..x", PR: 5}}, "bad"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, bare, base, gh := plannedRepo(t)
			ctx := context.Background()
			c.opt.Title = "child"
			head := gitT(t, dir, "rev-parse", "HEAD")
			_, err := PlanApprove(ctx, dir, base, c.opt)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("plan: err = %v, want one naming %q", err, c.want)
			}
			if _, err := Approve(ctx, dir, base, c.opt, "any"); err == nil {
				t.Error("approve went ahead")
			}
			if gitT(t, dir, "rev-parse", "HEAD") != head || len(gh.reqs) != 0 || gitT(t, bare, "for-each-ref", "refs/heads/agent") != "" {
				t.Error("a refused parent committed, pushed or opened a PR")
			}
		})
	}
}

// stackPR is GitHub's answer for PR n: state, merged, base branch.
func stackPR(n int, state string, merged bool, base string) string {
	b, _ := json.Marshal(map[string]any{
		"number": n, "html_url": fmt.Sprintf("https://127.0.0.1/acme/widgets/pull/%d", n), "state": state, "merged": merged,
		"head": map[string]string{"sha": headSHA}, "base": map[string]string{"ref": base, "sha": baseSHA},
	})
	return string(b)
}

// STACKED-PR step 2: when the parent PR is merged, the child PR's base moves
// from the parent's branch to the parent's own base: one PATCH naming only
// the base. A parent not merged, a child not open, or a child whose base is
// no longer the parent's branch is refused with nothing written; a child
// GitHub already moved is left as it is.
func TestParentMergeRetargetsChildPR(t *testing.T) {
	f := newFakeMergeGitHub(t)
	g := newTestGitHub(t)
	ctx := context.Background()
	f.set("GET "+repoPath+"/pulls/7", 200, stackPR(7, "closed", true, "main"))
	f.set("GET "+repoPath+"/pulls/8", 200, stackPR(8, "open", false, "feat-parent"))
	f.set("PATCH "+repoPath+"/pulls/8", 200, stackPR(8, "open", false, "main"))
	r, err := g.RetargetChild(ctx, 8, 7, "feat-parent")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Changed || r.Child != 8 || r.From != "feat-parent" || r.To != "main" {
		t.Errorf("retarget = %+v", r)
	}
	if n := f.called("PATCH " + repoPath + "/pulls/8"); n != 1 {
		t.Fatalf("PATCH calls = %d, want 1", n)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(f.bodies[len(f.bodies)-1]), &body)
	if len(body) != 1 || body["base"] != "main" {
		t.Errorf("PATCH body = %v, want only the base", body)
	}

	for _, c := range []struct {
		name          string
		parent, child string
		want          string
	}{
		{"parent open", stackPR(7, "open", false, "main"), stackPR(8, "open", false, "feat-parent"), "not merged"},
		{"child closed", stackPR(7, "closed", true, "main"), stackPR(8, "closed", false, "feat-parent"), "not open"},
		{"child base moved", stackPR(7, "closed", true, "main"), stackPR(8, "open", false, "dev"), "left as is"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := f.called("PATCH " + repoPath + "/pulls/8")
			f.set("GET "+repoPath+"/pulls/7", 200, c.parent)
			f.set("GET "+repoPath+"/pulls/8", 200, c.child)
			if _, err := g.RetargetChild(ctx, 8, 7, "feat-parent"); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %q", err, c.want)
			}
			if f.called("PATCH "+repoPath+"/pulls/8") != before {
				t.Error("a refused re-target wrote to GitHub")
			}
		})
	}

	before := f.called("PATCH " + repoPath + "/pulls/8")
	f.set("GET "+repoPath+"/pulls/7", 200, stackPR(7, "closed", true, "main"))
	f.set("GET "+repoPath+"/pulls/8", 200, stackPR(8, "open", false, "main"))
	if r, err := g.RetargetChild(ctx, 8, 7, "feat-parent"); err != nil || r.Changed {
		t.Errorf("a child GitHub already moved: %+v %v, want unchanged and no error", r, err)
	}
	if f.called("PATCH "+repoPath+"/pulls/8") != before {
		t.Error("an already moved child was written again")
	}
}
