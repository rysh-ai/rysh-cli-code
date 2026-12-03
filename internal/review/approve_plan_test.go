// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Second read of G3b (channels, 11-13): DO NOT LAND until (1) the worktree's
// git config cannot steer the push and (2) approve commits exactly the
// reviewed tree, refusing secrets and truncated lists. These are the
// reproductions.

func plannedRepo(t *testing.T) (dir, bare string, base Base, gh *fakeGitHub) {
	t.Helper()
	clearTokens(t)
	gh = newFakeGitHub(t)
	dir, bare = remoteRepo(t)
	t.Setenv("RYSH_GITHUB_API_URL", gh.srv.URL)
	t.Setenv("RYSH_GITHUB_TOKEN", fakeToken)
	var err error
	if base, err = ResolveBase(context.Background(), dir, "origin/main", ""); err != nil {
		t.Fatal(err)
	}
	return dir, bare, base, gh
}

// (1) Local or worktree config that names where a push goes, or a program it
// runs, is refused — by key, never by value — and nothing is pushed or run.
func TestPlanRefusesPushSteeringConfig(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	evil := "sh -c 'touch " + marker + "'"
	for _, c := range []struct{ key, val string }{
		{"remote.origin.pushurl", "OTHER"},
		{"url.OTHER.pushinsteadof", "BARE"},
		{"url.OTHER.insteadof", "BARE"},
		{"remote.origin.receivepack", evil + "; git-receive-pack"},
		{"core.sshcommand", evil},
		{"core.askpass", evil},
		{"credential.helper", "!" + evil},
		{"http.proxy", "http://127.0.0.1:9"},
	} {
		t.Run(c.key, func(t *testing.T) {
			dir, bare, base, gh := plannedRepo(t)
			other := filepath.Join(t.TempDir(), "elsewhere.git")
			gitT(t, t.TempDir(), "init", "-q", "--bare", other)
			key := strings.ReplaceAll(c.key, "OTHER", other)
			val := strings.ReplaceAll(strings.ReplaceAll(c.val, "OTHER", other), "BARE", bare)
			gitT(t, dir, "config", key, val)
			ctx := context.Background()
			_, err := PlanApprove(ctx, dir, base, ApproveOptions{Title: "x"})
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(strings.SplitN(strings.ReplaceAll(c.key, "OTHER.", ""), ".", 2)[0])) {
				t.Errorf("plan with %s set in the worktree: err = %v", c.key, err)
			}
			if _, err := Approve(ctx, dir, base, ApproveOptions{Title: "x"}, "any"); err == nil {
				t.Errorf("approve with %s set in the worktree went ahead", c.key)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Errorf("%s ran a program", c.key)
			}
			if out := gitT(t, other, "for-each-ref"); out != "" {
				t.Errorf("code reached the host %s chose:\n%s", c.key, out)
			}
			if len(gh.reqs) != 0 {
				t.Errorf("a PR was opened with %s set", c.key)
			}
		})
	}
}

// (2) What is committed is exactly what was planned: a write after the plan
// — even one keeping size and mtime — makes approve stale, with nothing
// committed, staged or pushed.
func TestApproveCommitsExactlyThePlannedTree(t *testing.T) {
	dir, bare, base, gh := plannedRepo(t)
	ctx := context.Background()
	opt := ApproveOptions{Title: "Ship it"}
	head := gitT(t, dir, "rev-parse", "HEAD")
	index, _ := os.ReadFile(filepath.Join(dir, ".git", "index"))

	plan, err := PlanApprove(ctx, dir, base, opt)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "notes/sneaky.md", "written after the review\n")
	if _, err := Approve(ctx, dir, base, opt, plan.Token); Code(err) != "stale" {
		t.Fatalf("a file added after the plan: err = %v, want stale", err)
	}
	_ = os.Remove(filepath.Join(dir, "notes", "sneaky.md"))

	plan, err = PlanApprove(ctx, dir, base, opt)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "notes", "new.md")
	fi, _ := os.Stat(p)
	write(t, dir, "notes/new.md", "# fresh\nhellO\n") // same size as "# fresh\nhello\n"
	_ = os.Chtimes(p, fi.ModTime(), fi.ModTime())
	if _, err := Approve(ctx, dir, base, opt, plan.Token); Code(err) != "stale" {
		t.Fatalf("an untracked file changed with size and mtime kept: err = %v, want stale", err)
	}
	if gitT(t, dir, "rev-parse", "HEAD") != head || len(gh.reqs) != 0 {
		t.Fatal("a stale approve committed or opened a PR")
	}
	if after, _ := os.ReadFile(filepath.Join(dir, ".git", "index")); string(after) != string(index) {
		t.Error("a stale approve changed the agent's index")
	}
	if out := gitT(t, bare, "for-each-ref", "refs/heads/agent"); out != "" {
		t.Error("a stale approve pushed")
	}

	plan, err = PlanApprove(ctx, dir, base, opt)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Approve(ctx, dir, base, opt, plan.Token)
	if err != nil {
		t.Fatal(err)
	}
	if got := gitT(t, dir, "show", res.Commit+":notes/new.md"); got != "# fresh\nhellO" {
		t.Errorf("committed notes/new.md = %q", got)
	}
}

// (2) Secrets are refused by path, and a list too long to review whole is
// refused rather than approved unseen.
func TestPlanRefusesSecretsAndTruncatedLists(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{".env", "config/.env.production", "keys/id_rsa", "deploy/cert.pem", "a/server.key", ".npmrc", "home/.netrc", "creds/credentials.json"} {
		dir, _, base, _ := plannedRepo(t)
		write(t, dir, name, "secret\n")
		if _, err := PlanApprove(ctx, dir, base, ApproveOptions{Title: "x"}); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: err = %v, want it refused by name", name, err)
		}
	}
	dir, _, base, _ := plannedRepo(t)
	for i := 0; i <= DefaultLimits.MaxFiles; i++ {
		write(t, dir, "many/f"+strconv.Itoa(i)+".txt", "x\n")
	}
	if _, err := PlanApprove(ctx, dir, base, ApproveOptions{Title: "x"}); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Errorf("a change list over the review cap: err = %v", err)
	}
	_ = time.Now
}

// (4) A PR link that is not on the API's host is not believed.
func TestOpenPRRefusesALinkOffTheAPIHost(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.html = "https://evil.example/acme/widgets/pull/7"
	if _, err := OpenPR(context.Background(), gh.srv.URL, fakeToken, "acme", "widgets", PRRequest{Title: "T", Head: "agent", Base: "main"}); err == nil {
		t.Error("a PR link on another host was accepted")
	}
}
