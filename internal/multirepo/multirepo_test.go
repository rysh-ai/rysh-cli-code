// SPDX-License-Identifier: Apache-2.0

package multirepo

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/review"
	"github.com/rysh-ai/rysh-cli-code/internal/taskboard"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// G8 (root out/cli-core-g8-design.md): one task across several repos. Each
// test builds throwaway repos with local bare remotes and a fake GitHub on
// 127.0.0.1; nothing leaves the machine.

const fakeToken = "fake-multirepo-token-for-tests"

func git(t *testing.T, dir string, args ...string) string {
	wintest.NeedTool(t, "git") // G10: the Windows host has no git; a stated skip, never a pass
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid",
		"-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitOK(dir string, args ...string) bool {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	return cmd.Run() == nil
}

// repoWithRemote is a repo named name with main pushed to a bare remote at
// <tmp>/acme/<name>.git.
func repoWithRemote(t *testing.T, name string) (root, bare string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(base, name)
	bare = filepath.Join(base, "acme", name+".git")
	for _, d := range []string{root, bare} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git(t, bare, "init", "-q", "--bare")
	git(t, root, "init", "-q")
	write(t, root, "README.md", name+"\n")
	write(t, root, ".gitignore", ".rysh/\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-q", "-m", "init")
	git(t, root, "remote", "add", "origin", bare)
	git(t, root, "push", "-q", "origin", "main")
	git(t, root, "fetch", "-q", "origin")
	git(t, root, "branch", "-q", "--set-upstream-to=origin/main", "main")
	return root, bare
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

type fakeGitHub struct {
	mu    sync.Mutex
	paths []string
	srv   *httptest.Server
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		f.mu.Lock()
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 1, "html_url": "https://127.0.0.1" + r.URL.Path})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func gh(t *testing.T) *fakeGitHub {
	for _, n := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		t.Setenv(n, "")
		os.Unsetenv(n)
	}
	f := newFakeGitHub(t)
	t.Setenv("RYSH_GITHUB_API_URL", f.srv.URL)
	t.Setenv("RYSH_GITHUB_TOKEN", fakeToken)
	return f
}

// twoRepos is a started task over server and client.
func twoRepos(t *testing.T) (repos []taskboard.TaskRepo, bares map[string]string) {
	t.Helper()
	sRoot, sBare := repoWithRemote(t, "server")
	cRoot, cBare := repoWithRemote(t, "client")
	rs, err := Resolve([]string{sRoot, cRoot})
	if err != nil {
		t.Fatal(err)
	}
	rs, err = Start(context.Background(), "t1", rs)
	if err != nil {
		t.Fatal(err)
	}
	return rs, map[string]string{"server": sBare, "client": cBare}
}

func TestResolveNamesEachRepoAndRefusesDuplicatesAndNonRepos(t *testing.T) {
	sRoot, _ := repoWithRemote(t, "server")
	rs, err := Resolve([]string{filepath.Join(sRoot, "."), sRoot + "/"})
	if err == nil {
		t.Fatalf("the same repo twice must be refused: %+v", rs)
	}
	if _, err := Resolve([]string{t.TempDir()}); err == nil {
		t.Fatal("a dir that is not a git repo must be refused")
	}
	other, _ := repoWithRemote(t, "server") // a second repo also named server
	if _, err := Resolve([]string{sRoot, other}); err == nil {
		t.Fatal("two repos with the same name must be refused (server:path would be ambiguous)")
	}
	rs, err = Resolve([]string{sRoot})
	if err != nil || len(rs) != 1 || rs[0].Root != sRoot || Name(rs[0]) != "server" {
		t.Fatalf("%+v %v", rs, err)
	}
}

func TestStartMakesOneWorktreePerRepoOnTheTaskBranch(t *testing.T) {
	repos, _ := twoRepos(t)
	for _, r := range repos {
		if r.Branch != "task/t1" || r.Base != "origin/main" || r.Worktree == "" {
			t.Fatalf("%+v", r)
		}
		if got := git(t, r.Worktree, "rev-parse", "--abbrev-ref", "HEAD"); got != "task/t1" {
			t.Errorf("%s is on %s", r.Worktree, got)
		}
	}
	again, err := Start(context.Background(), "t1", repos)
	if err != nil || again[0].Worktree != repos[0].Worktree {
		t.Fatalf("a second start must be a no-op: %+v %v", again, err)
	}
}

// All or nothing: a failure on the second repo removes the first's worktree.
func TestStartIsAllOrNothing(t *testing.T) {
	sRoot, _ := repoWithRemote(t, "server")
	cRoot, _ := repoWithRemote(t, "client")
	git(t, cRoot, "branch", "task/t2") // someone else's branch of that name
	rs, err := Resolve([]string{sRoot, cRoot})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Start(context.Background(), "t2", rs); err == nil {
		t.Fatal("a repo with a foreign task/t2 branch must refuse the start")
	}
	if gitOK(sRoot, "rev-parse", "--verify", "-q", "refs/heads/task/t2") {
		t.Error("server got a task/t2 branch although the start failed")
	}
	if _, err := os.Stat(filepath.Join(sRoot, ".rysh", "worktrees", "task-t2")); err == nil {
		t.Error("server kept a worktree although the start failed")
	}
}

func TestOneReviewListsEveryRepoTagged(t *testing.T) {
	repos, _ := twoRepos(t)
	write(t, repos[0].Worktree, "api/field.go", "package api\n")
	write(t, repos[1].Worktree, "src/field.ts", "export {}\n")
	files, err := Diff(context.Background(), repos)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, rf := range files {
		for _, f := range rf.List.Files {
			got[rf.Repo+":"+f.Path] = true
		}
	}
	if !got["server:api/field.go"] || !got["client:src/field.ts"] || len(got) != 2 {
		t.Fatalf("review %v", got)
	}
}

func TestApprovePushesEveryRepo(t *testing.T) {
	f := gh(t)
	repos, bares := twoRepos(t)
	write(t, repos[0].Worktree, "api/field.go", "package api\n")
	write(t, repos[1].Worktree, "src/field.ts", "export {}\n")
	ctx := context.Background()
	opt := review.ApproveOptions{Title: "Rename the field"}
	plan, err := PlanApprove(ctx, repos, opt)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Repos) != 2 || plan.Token == "" {
		t.Fatalf("plan %+v", plan)
	}
	rs, err := Approve(ctx, repos, opt, plan.Token)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if !r.Pushed || r.Result.PR.Number != 1 {
			t.Errorf("%s: %+v", r.Repo, r)
		}
		if got := git(t, bares[r.Repo], "rev-parse", "refs/heads/task/t1"); got != r.Result.Commit {
			t.Errorf("%s remote has %s, commit %s", r.Repo, got, r.Result.Commit)
		}
	}
	if len(f.paths) != 2 {
		t.Fatalf("PRs %v", f.paths)
	}
}

// The combined token goes stale when either repo changes after the plan.
func TestCombinedTokenGoesStaleOnEitherRepo(t *testing.T) {
	gh(t)
	repos, bares := twoRepos(t)
	write(t, repos[0].Worktree, "a.go", "package a\n")
	write(t, repos[1].Worktree, "b.ts", "1\n")
	ctx := context.Background()
	opt := review.ApproveOptions{Title: "x"}
	plan, err := PlanApprove(ctx, repos, opt)
	if err != nil {
		t.Fatal(err)
	}
	write(t, repos[1].Worktree, "b.ts", "2\n")
	if _, err := Approve(ctx, repos, opt, plan.Token); review.Code(err) != "stale" {
		t.Fatalf("approve after client changed: %v", err)
	}
	for name, bare := range bares {
		if gitOK(bare, "rev-parse", "--verify", "-q", "refs/heads/task/t1") {
			t.Errorf("%s was pushed although the plan was stale", name)
		}
	}
	if git(t, repos[0].Worktree, "status", "--porcelain") == "" {
		t.Error("server committed although the plan was stale")
	}
}

// A commit failure in the second repo pushes nothing anywhere.
func TestACommitFailurePushesNothing(t *testing.T) {
	gh(t)
	repos, bares := twoRepos(t)
	write(t, repos[0].Worktree, "a.go", "package a\n")
	write(t, repos[1].Worktree, "b.ts", "1\n")
	ctx := context.Background()
	opt := review.ApproveOptions{Title: "x"}
	plan, err := PlanApprove(ctx, repos, opt)
	if err != nil {
		t.Fatal(err)
	}
	// client's commit will fail: its object dir is read-only.
	objs := filepath.Join(repos[1].Root, ".git", "objects")
	if err := os.Chmod(objs, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(objs, 0o755) })
	rs, err := Approve(ctx, repos, opt, plan.Token)
	if err == nil {
		t.Fatal("a failed commit must fail the approve")
	}
	for name, bare := range bares {
		if gitOK(bare, "rev-parse", "--verify", "-q", "refs/heads/task/t1") {
			t.Errorf("%s was pushed although client's commit failed", name)
		}
	}
	for _, r := range rs {
		if r.Pushed {
			t.Errorf("%s reported pushed", r.Repo)
		}
	}
}

// A push failure after an earlier repo pushed is reported per repo.
func TestAPushFailureIsReportedPerRepo(t *testing.T) {
	gh(t)
	repos, bares := twoRepos(t)
	write(t, repos[0].Worktree, "a.go", "package a\n")
	write(t, repos[1].Worktree, "b.ts", "1\n")
	ctx := context.Background()
	opt := review.ApproveOptions{Title: "x"}
	plan, err := PlanApprove(ctx, repos, opt)
	if err != nil {
		t.Fatal(err)
	}
	// client's remote refuses every push.
	hook := filepath.Join(bares["client"], "hooks", "pre-receive")
	write(t, filepath.Dir(hook), "pre-receive", "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	rs, err := Approve(ctx, repos, opt, plan.Token)
	if err == nil {
		t.Fatal("a refused push must fail the approve")
	}
	byName := map[string]RepoResult{}
	for _, r := range rs {
		byName[r.Repo] = r
	}
	if !byName["server"].Pushed || byName["client"].Pushed || byName["client"].Err == "" {
		t.Fatalf("results %+v", rs)
	}
	if !gitOK(bares["server"], "rev-parse", "--verify", "-q", "refs/heads/task/t1") {
		t.Error("server's push is not on its remote")
	}
}

// SC-E2 (security-lead ledger 435): a file the env copy put into a worktree must never reach a commit. Approve runs
// `git add -A`, so a copied path that is tracked, staged, or no longer git-ignored refuses the plan.
func TestApproveRefusesACopiedFileThatWouldBeCommitted(t *testing.T) {
	gh(t)
	ctx := context.Background()
	opt := review.ApproveOptions{Title: "x"}

	repos, _ := twoRepos(t)
	write(t, repos[0].Worktree, ".env", "A=1\n")
	write(t, repos[0].Worktree, "api/field.go", "package api\n")
	repos[0].Copied = []string{".env"}
	if _, err := PlanApprove(ctx, repos, opt); err == nil || !strings.Contains(err.Error(), "copied file .env") {
		t.Fatalf("not ignored: %v", err)
	}
	write(t, repos[0].Worktree, ".gitignore", ".rysh/\n.env\n")
	if _, err := PlanApprove(ctx, repos, opt); err != nil {
		t.Fatalf("ignored copy refused: %v", err)
	}
	git(t, repos[0].Worktree, "add", "-f", ".env")
	if _, err := PlanApprove(ctx, repos, opt); err == nil || !strings.Contains(err.Error(), "copied file .env") {
		t.Fatalf("staged: %v", err)
	}
	if _, err := Approve(ctx, repos, opt, "any"); err == nil || !strings.Contains(err.Error(), "copied file .env") {
		t.Fatalf("approve: %v", err)
	}
}
