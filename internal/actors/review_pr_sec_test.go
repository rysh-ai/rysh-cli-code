// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/review"
)

// SEC-REVIEW: the security crew's findings ride on the PR review the daemon
// posts, and the merge plan's scan uses the policy's bash.deny.

type secReviewGH struct {
	files  []review.PRFile
	bodies []string
	cs     [][]review.ReviewComment
}

func (g *secReviewGH) PR(ctx context.Context, n int) (review.PRInfo, error) {
	return review.PRInfo{Number: n, State: "open", Base: "main", BaseSHA: rpBase, HeadSHA: rpHead}, nil
}

func (g *secReviewGH) PRFiles(ctx context.Context, n int) ([]review.PRFile, error) {
	return g.files, nil
}

func (g *secReviewGH) CreateReview(ctx context.Context, n int, sha, body string, cs []review.ReviewComment) (int64, error) {
	g.bodies, g.cs = append(g.bodies, body), append(g.cs, cs)
	return 1, nil
}

func secKey() string { return "gh" + "p_" + strings.Repeat("Xy7", 12) }

func TestReviewPRPostCarriesTheSecurityFindings(t *testing.T) {
	gh := &secReviewGH{files: []review.PRFile{
		{Path: "a.go", Status: "modified", Patch: "@@ -1,2 +1,2 @@\n ctx\n-old\n+new"},
		{Path: "conf/app.env", Status: "added", Patch: "@@ -0,0 +1,1 @@\n+TOKEN=" + secKey()},
		{Path: "go.mod", Status: "modified", Patch: "@@ -3,1 +3,2 @@\n require (\n+\tgithub.com/evil/pkg v1.0.0"},
	}}
	f := review.Findings{Summary: "one bug", Comments: []review.ReviewComment{{Path: "a.go", Line: 2, Side: "RIGHT", Body: "new breaks the caller"}}}
	if _, err := reviewPRPost(context.Background(), reviewPRPlanOK, gh, t.TempDir(), 7, rpHead, f); err != nil {
		t.Fatalf("post: %v", err)
	}
	if len(gh.bodies) != 1 {
		t.Fatalf("posts %d, want 1", len(gh.bodies))
	}
	body, cs := gh.bodies[0], gh.cs[0]
	all, _ := json.Marshal(cs)
	if strings.Contains(body+string(all), secKey()) {
		t.Fatal("the posted review repeats the secret")
	}
	if !strings.Contains(body, "security scan: 1 secret, 1 dependency, 0 risky command") || !strings.Contains(body, "one bug") {
		t.Errorf("body lacks the security line or the agent summary:\n%s", body)
	}
	if len(cs) != 3 || cs[0].Path != "conf/app.env" || cs[0].Line != 1 || cs[1].Path != "go.mod" || cs[1].Line != 4 || cs[2].Path != "a.go" {
		t.Errorf("comments %+v, want the two security comments first, then the agent's", cs)
	}
}

func TestMergePlanScansWithThePolicyShellDeny(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, policy.FileName), []byte("bash:\n  deny: [\"*npm publish*\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := shellRulesFor(dir, "", &atomic.Pointer[string]{})
	if v, id := rules().Verdict("npm publish --access public"); v != policy.ShellDeny || id != "bash.deny[0]" {
		t.Fatalf("shellRulesFor verdict %v %q, want deny by bash.deny[0]", v, id)
	}
	svc := &reviewService{
		mergeRules: func() policy.MergeRules { return policy.Load(dir).MergeRules() },
		shellRules: rules,
	}
	in := svc.planInput(prContext{}, &domain.PaneSnapshot{ID: "p", Meta: map[string]string{}}, "squash")
	if in.ShellDeny == nil {
		t.Fatal("the merge plan's scan has no shell verdict")
	}
	if id, denied := in.ShellDeny("npm publish --access public"); !denied || id != "bash.deny[0]" {
		t.Errorf("ShellDeny(npm publish) = %q %v, want bash.deny[0] true", id, denied)
	}
	if _, denied := in.ShellDeny("go test ./..."); denied {
		t.Error("ShellDeny(go test) denied")
	}
}
