// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

// G8 (root out/cli-core-g8-design.md): approve in two steps, so a task over
// several repos can commit every repo before it pushes any. ApproveCommit
// checks the plan token and commits, touching no remote; Publish pushes and
// opens the PR. Approve is the two in a row (G3b's tests stay as they are).
func TestApproveCommitTouchesNoRemoteUntilPublish(t *testing.T) {
	clearTokens(t)
	gh := newFakeGitHub(t)
	dir, bare := remoteRepo(t)
	ctx := context.Background()
	t.Setenv("RYSH_GITHUB_API_URL", gh.srv.URL)
	t.Setenv("RYSH_GITHUB_TOKEN", fakeToken)
	base, err := ResolveBase(ctx, dir, "origin/main", "")
	if err != nil {
		t.Fatal(err)
	}
	opt := ApproveOptions{Title: "Ship it"}
	plan, err := PlanApprove(ctx, dir, base, opt)
	if err != nil {
		t.Fatal(err)
	}

	head := gitT(t, dir, "rev-parse", "HEAD")
	if _, err := ApproveCommit(ctx, dir, base, opt, "0123456789abcdef0123456789abcdef"); Code(err) != "stale" {
		t.Fatalf("a stale token: %v", err)
	}
	if gitT(t, dir, "rev-parse", "HEAD") != head {
		t.Fatal("a stale token committed")
	}

	st, err := ApproveCommit(ctx, dir, base, opt, plan.Token)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Result.Committed || gitT(t, dir, "rev-parse", "HEAD") != st.Result.Commit {
		t.Fatalf("not committed: %+v", st.Result)
	}
	if out, err := gitE(bare, "rev-parse", "--verify", "-q", "refs/heads/agent"); err == nil && out != "" {
		t.Fatal("ApproveCommit pushed")
	}
	if len(gh.reqs) != 0 {
		t.Fatal("ApproveCommit opened a PR")
	}

	res, err := st.Publish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := gitT(t, bare, "rev-parse", "refs/heads/agent"); got != res.Commit || res.PR.Number != 7 || len(gh.reqs) != 1 {
		t.Fatalf("after Publish: remote %s, result %+v, PRs %d", got, res, len(gh.reqs))
	}
}

// gitE is git in dir that reports an error instead of failing the test.
func gitE(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
