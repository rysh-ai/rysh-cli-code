// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// G3b B2: approve → commit → push → open the PR. Every test runs against a
// local bare remote and a fake GitHub (httptest); the token is a fake value
// the test sets. Proofs run with the real token names unset.

const fakeToken = "fake-review-token-for-tests"

func clearTokens(t *testing.T) {
	for _, n := range []string{"RYSH_GITHUB_TOKEN", "GITHUB_TOKEN", "GH_TOKEN", "RYSH_GITHUB_API_URL"} {
		t.Setenv(n, "")
		os.Unsetenv(n)
	}
}

// remoteRepo is agentRepo with a bare origin at <tmp>/acme/widgets.git that
// has main.
func remoteRepo(t *testing.T) (dir, bare string) {
	t.Helper()
	dir, _ = agentRepo(t)
	bare = filepath.Join(t.TempDir(), "acme", "widgets.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, bare, "init", "-q", "--bare")
	gitT(t, dir, "remote", "add", "origin", bare)
	gitT(t, dir, "push", "-q", "origin", "main")
	gitT(t, dir, "fetch", "-q", "origin")
	return dir, bare
}

func TestCommitStagesEverythingButIgnoredAndRunsNoHook(t *testing.T) {
	dir, _ := agentRepo(t)
	ctx := context.Background()
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hooks := t.TempDir()
	for _, h := range []string{"pre-commit", "commit-msg", "post-commit"} {
		_ = os.WriteFile(filepath.Join(hooks, h), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, ".git", "hooks", h), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755)
	}
	gitT(t, dir, "config", "core.hooksPath", hooks)
	write(t, dir, ".gitignore", "build/\n")
	write(t, dir, "build/out.o", "object")

	sha, committed, err := Commit(ctx, dir, "review: approved changes")
	if err != nil {
		t.Fatal(err)
	}
	if !committed || sha != gitT(t, dir, "rev-parse", "HEAD") {
		t.Fatalf("commit = %q committed=%v, HEAD %s", sha, committed, gitT(t, dir, "rev-parse", "HEAD"))
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a hook the repository configured ran")
	}
	files := gitT(t, dir, "show", "--name-only", "--format=", "HEAD")
	for _, want := range []string{"keep.go", "notes/new.md", "new-name.txt", ".gitignore"} {
		if !strings.Contains(files, want) {
			t.Errorf("commit lacks %s:\n%s", want, files)
		}
	}
	if strings.Contains(files, "build/") {
		t.Error("a gitignored file was committed")
	}
	if msg := gitT(t, dir, "log", "-1", "--format=%s"); msg != "review: approved changes" {
		t.Errorf("message = %q", msg)
	}
	if st := gitT(t, dir, "status", "--porcelain"); st != "" {
		t.Errorf("worktree not clean after commit:\n%s", st)
	}
	again, committed, err := Commit(ctx, dir, "nothing")
	if err != nil || committed || again != sha {
		t.Errorf("clean worktree: %q committed=%v err=%v, want HEAD unchanged", again, committed, err)
	}
}

func TestPushSendsTheBranchAndNeverForces(t *testing.T) {
	dir, bare := remoteRepo(t)
	ctx := context.Background()
	if _, _, err := Commit(ctx, dir, "work"); err != nil {
		t.Fatal(err)
	}
	if err := Push(ctx, dir, bare, "HEAD", "agent"); err != nil {
		t.Fatal(err)
	}
	if got := gitT(t, bare, "rev-parse", "refs/heads/agent"); got != gitT(t, dir, "rev-parse", "HEAD") {
		t.Fatalf("remote agent = %s", got)
	}
	// Rewrite local history: a push now needs force, and must not get it.
	gitT(t, dir, "commit", "-q", "--amend", "-m", "rewritten")
	if err := Push(ctx, dir, bare, "HEAD", "agent"); err == nil {
		t.Error("a non-fast-forward push succeeded; approve never forces")
	}

	t.Setenv("RYSH_REVIEW_TEST_UNRELATED", "x")
	allowed := map[string]bool{"PATH": true, "HOME": true, "TMPDIR": true, "LANG": true, "LC_ALL": true,
		"SSH_AUTH_SOCK": true, "GIT_TERMINAL_PROMPT": true, "GIT_OPTIONAL_LOCKS": true}
	env := pushEnv()
	if len(env) == 0 {
		t.Fatal("no push environment")
	}
	for _, kv := range env {
		if name := strings.SplitN(kv, "=", 2)[0]; !allowed[name] {
			t.Errorf("push environment carries %s; only the allow-list goes to git push", name)
		}
	}
}

func TestPRTargetAndAPIBase(t *testing.T) {
	clearTokens(t)
	for _, c := range []struct{ url, owner, repo string }{
		{"git@github.com:acme/widgets.git", "acme", "widgets"},
		{"https://github.com/acme/widgets", "acme", "widgets"},
		{"ssh://git@github.com/acme/widgets.git", "acme", "widgets"},
	} {
		o, r, err := PRTarget(c.url, "https://api.github.com")
		if err != nil || o != c.owner || r != c.repo {
			t.Errorf("%s -> %s/%s %v", c.url, o, r, err)
		}
	}
	for _, bad := range []string{"https://gitlab.com/acme/widgets", "/srv/git/acme/widgets.git", "https://github.com/onlyowner"} {
		if _, _, err := PRTarget(bad, "https://api.github.com"); err == nil {
			t.Errorf("%s accepted for api.github.com", bad)
		}
	}
	// A configured API (GHES, tests) takes the URL's last two path segments.
	if o, r, err := PRTarget("/srv/git/acme/widgets.git", "http://127.0.0.1:9"); err != nil || o != "acme" || r != "widgets" {
		t.Errorf("configured API: %s/%s %v", o, r, err)
	}

	if b, err := APIBase(); err != nil || b != "https://api.github.com" {
		t.Errorf("default API = %q %v", b, err)
	}
	for _, ok := range []string{"https://ghe.example.invalid/api/v3", "http://127.0.0.1:8080", "http://[::1]:8080"} {
		t.Setenv("RYSH_GITHUB_API_URL", ok)
		if b, err := APIBase(); err != nil || b != strings.TrimRight(ok, "/") {
			t.Errorf("%s -> %q %v", ok, b, err)
		}
	}
	for _, bad := range []string{"http://api.example.invalid", "ftp://127.0.0.1", "not a url"} {
		t.Setenv("RYSH_GITHUB_API_URL", bad)
		if _, err := APIBase(); err == nil {
			t.Errorf("%s accepted: the token would travel in clear text or to nowhere", bad)
		}
	}
}

func TestGitHubTokenByNameOnly(t *testing.T) {
	clearTokens(t)
	_, _, err := GitHubToken()
	if err == nil {
		t.Fatal("no token set, but one was found")
	}
	for _, n := range []string{"RYSH_GITHUB_TOKEN", "GITHUB_TOKEN", "GH_TOKEN"} {
		if !strings.Contains(err.Error(), n) {
			t.Errorf("the error does not name %s: %v", n, err)
		}
	}
	t.Setenv("GH_TOKEN", fakeToken)
	if v, name, err := GitHubToken(); err != nil || name != "GH_TOKEN" || v != fakeToken {
		t.Errorf("GH_TOKEN: name %q err %v", name, err)
	}
	t.Setenv("RYSH_GITHUB_TOKEN", fakeToken+"-rysh")
	if _, name, _ := GitHubToken(); name != "RYSH_GITHUB_TOKEN" {
		t.Errorf("RYSH_GITHUB_TOKEN does not come first: %q", name)
	}
}

// fakeGitHub records pull-request requests and answers like GitHub.
type fakeGitHub struct {
	mu   sync.Mutex
	reqs []PRRequest
	auth []string
	path []string
	fail bool
	html string // the html_url it answers with
	srv  *httptest.Server
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{html: "https://127.0.0.1/acme/widgets/pull/7"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req PRRequest
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		f.reqs, f.auth, f.path = append(f.reqs, req), append(f.auth, r.Header.Get("Authorization")), append(f.path, r.Method+" "+r.URL.Path)
		fail, html := f.fail, f.html
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"message":"Validation Failed","errors":[{"message":"A pull request already exists"}]}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"number":7,"html_url":"`+html+`"}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func TestOpenPRPostsOnceToTheAPI(t *testing.T) {
	gh := newFakeGitHub(t)
	ctx := context.Background()
	pr, err := OpenPR(ctx, gh.srv.URL, fakeToken, "acme", "widgets", PRRequest{Title: "T", Head: "agent", Base: "main", Body: "B", Draft: true})
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 7 || !strings.HasSuffix(pr.URL, "/pull/7") {
		t.Errorf("pr = %+v", pr)
	}
	if len(gh.reqs) != 1 || gh.path[0] != "POST /repos/acme/widgets/pulls" || gh.auth[0] != "Bearer "+fakeToken {
		t.Fatalf("requests %v %v (auth set: %v)", gh.path, gh.reqs, len(gh.auth) == 1 && gh.auth[0] != "")
	}
	if r := gh.reqs[0]; r.Title != "T" || r.Head != "agent" || r.Base != "main" || r.Body != "B" || !r.Draft {
		t.Errorf("request = %+v", r)
	}
	gh.fail = true
	_, err = OpenPR(ctx, gh.srv.URL, fakeToken, "acme", "widgets", PRRequest{Title: "T", Head: "agent", Base: "main"})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("GitHub's refusal is not reported: %v", err)
	}
	if err != nil && strings.Contains(err.Error(), fakeToken) {
		t.Error("an error carries the token")
	}
}

func TestApproveCommitsPushesAndOpensThePR(t *testing.T) {
	clearTokens(t)
	gh := newFakeGitHub(t)
	dir, bare := remoteRepo(t)
	ctx := context.Background()
	t.Setenv("RYSH_GITHUB_API_URL", gh.srv.URL)
	base, err := ResolveBase(ctx, dir, "origin/main", "")
	if err != nil {
		t.Fatal(err)
	}

	// No token: no plan, nothing committed or pushed.
	head := gitT(t, dir, "rev-parse", "HEAD")
	if _, err := PlanApprove(ctx, dir, base, ApproveOptions{Title: "Ship it"}); err == nil {
		t.Fatal("a plan without a GitHub token")
	}
	if gitT(t, dir, "rev-parse", "HEAD") != head || len(gh.reqs) != 0 {
		t.Fatal("planning committed or called GitHub")
	}

	t.Setenv("RYSH_GITHUB_TOKEN", fakeToken)
	if _, err := PlanApprove(ctx, dir, base, ApproveOptions{Title: "x", Branch: "main"}); err == nil {
		t.Error("a PR from main into main was planned")
	}
	opt := ApproveOptions{Title: "Ship it", Body: "Reviewed in rysh."}
	plan, err := PlanApprove(ctx, dir, base, opt)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Repo != "acme/widgets" || plan.Branch != "agent" || plan.Base != "main" || plan.Remote != "origin" ||
		plan.PushURL != bare || plan.Files == 0 || plan.Untracked != 1 || plan.Token == "" || plan.Head != head {
		t.Errorf("plan = %+v", plan)
	}
	if _, err := Approve(ctx, dir, base, opt, "0123456789abcdef0123456789abcdef"); Code(err) != "stale" {
		t.Errorf("approve with another plan's token: %v, want stale", err)
	}
	res, err := Approve(ctx, dir, base, opt, plan.Token)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Committed || res.Branch != "agent" || res.Base != "main" || res.Remote != "origin" || res.PR.Number != 7 {
		t.Errorf("result = %+v", res)
	}
	if got := gitT(t, bare, "rev-parse", "refs/heads/agent"); got != res.Commit {
		t.Errorf("remote agent = %s, commit %s", got, res.Commit)
	}
	if got := gitT(t, dir, "rev-parse", "HEAD"); got != res.Commit {
		t.Errorf("the agent's branch is at %s, not the approved commit %s", got, res.Commit)
	}
	if st := gitT(t, dir, "status", "--porcelain"); st != "" {
		t.Errorf("worktree and index disagree with the approved commit:\n%s", st)
	}
	if len(gh.reqs) != 1 || gh.reqs[0].Head != "agent" || gh.reqs[0].Base != "main" || gh.reqs[0].Title != "Ship it" {
		t.Errorf("PR requests = %+v", gh.reqs)
	}

	gitT(t, dir, "checkout", "-q", "--detach")
	if _, err := PlanApprove(ctx, dir, base, ApproveOptions{Title: "x"}); err == nil {
		t.Error("a plan on a detached HEAD with no branch named")
	}
}

// GT-1 (safegit) forbids every transport; approve's push re-allows exactly
// file, ssh and https. git:// and plain http stay refused before any
// connection is tried.
func TestPushAllowsOnlyFileSSHAndHTTPS(t *testing.T) {
	dir, _ := remoteRepo(t)
	ctx := context.Background()
	for _, u := range []string{"http://127.0.0.1:9/acme/widgets.git", "git://127.0.0.1:9/acme/widgets.git"} {
		err := Push(ctx, dir, u, "HEAD", "agent")
		if err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("push to %s: err = %v, want the transport refused", u, err)
		}
	}
}

// With a configured API (GitHub Enterprise Server), the push URL must be on
// the API's own host: remote.origin.url is repository config the agent can
// set, and the code must not go to one host while the PR opens on another. A
// local path is only for a loopback API (tests).
func TestPRTargetKeepsTheConfiguredAPIsHost(t *testing.T) {
	ghes := "https://ghe.example.invalid/api/v3"
	for _, ok := range []string{"git@ghe.example.invalid:acme/widgets.git", "https://ghe.example.invalid/acme/widgets"} {
		if o, r, err := PRTarget(ok, ghes); err != nil || o != "acme" || r != "widgets" {
			t.Errorf("%s on %s: %s/%s %v", ok, ghes, o, r, err)
		}
	}
	for _, bad := range []string{"git@evil.example:acme/widgets.git", "https://evil.example/acme/widgets", "/srv/git/acme/widgets.git"} {
		if _, _, err := PRTarget(bad, ghes); err == nil {
			t.Errorf("%s accepted for %s: the code would go elsewhere than the PR", bad, ghes)
		}
	}
	if _, _, err := PRTarget("/srv/git/acme/widgets.git", "http://127.0.0.1:9"); err != nil {
		t.Errorf("a local remote with a loopback API (tests): %v", err)
	}
}
