// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
	"github.com/rysh-ai/rysh-cli-code/internal/worktree"
)

// G8 (multi-repo task) end to end, over two repositories. The contract is
// cli-core's (11-14 20:52Z), written down in out/g8-e2e-spec.md:
//
//  1. ##task add <title> --repo A --repo B records each repo's root.
//  2. ##task start <id> makes one worktree per repo on branch task/<id>, at
//     worktree.Dir(root, branch), and records {repo, path, branch} on the
//     task; a second start changes nothing; a repo that is not a git repo
//     refuses the whole start and creates nothing.
//  3. ##review --task <id> is ONE review over both worktrees: every changed
//     file and every comment carries its repo.
//  4. ##review approve --task <id> plans both, commits both, then pushes
//     both. A failure at the plan or commit stage pushes nothing; a push
//     failure after another repo's push went out is reported per repo.
//
// Every command string the contract names is in this file once, so a rename
// on cli-core's branch is a one-line change here.

var g8TaskID = regexp.MustCompile(`\bt-[0-9a-f]{12}\b`)

// g8Task is the part of `##task show --json` this test reads: Task.Repos as
// in cli-core's design note (out/cli-core-g8-design.md, "Data").
type g8Task struct {
	ID    string `json:"id"`
	Repos []struct {
		Root     string `json:"root"`
		Base     string `json:"base"`
		Branch   string `json:"branch"`
		Worktree string `json:"worktree"`
	} `json:"repos"`
}

// started reports whether start recorded a worktree for every repo.
func (task g8Task) started() int {
	n := 0
	for _, r := range task.Repos {
		if r.Worktree != "" {
			n++
		}
	}
	return n
}

// g8Repo is one fixture repository with a local bare remote.
type g8Repo struct {
	name string // basename: the repo tag in review output
	root string // real path (macOS temp dirs sit behind /var -> /private/var)
	bare string // <tmp>/remotes/acme/<name>.git
}

// g8Git runs git in dir with a fixed identity and no signing.
func g8Git(t *testing.T, dir string, args ...string) string {
	wintest.NeedTool(t, "git") // G10: the Windows host has no git; a stated skip, never a pass
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid",
		"-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// g8NewRepo makes <tmp>/<name> with one commit on main, pushed to its bare
// remote, with identity set in the repo config (approve commits there).
func g8NewRepo(t *testing.T, tmp, name, file, content string) g8Repo {
	t.Helper()
	root := filepath.Join(tmp, name)
	bare := filepath.Join(tmp, "remotes", "acme", name+".git")
	for _, d := range []string{root, bare} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	g8Git(t, bare, "init", "-q", "--bare")
	g8Git(t, root, "init", "-q")
	g8Git(t, root, "config", "user.name", "t")
	g8Git(t, root, "config", "user.email", "t@example.invalid")
	g8Git(t, root, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(root, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	g8Git(t, root, "add", "-A")
	g8Git(t, root, "commit", "-q", "-m", "base")
	g8Git(t, root, "remote", "add", "origin", bare)
	g8Git(t, root, "push", "-q", "origin", "main")
	g8Git(t, root, "fetch", "-q", "origin")
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return g8Repo{name: name, root: real, bare: bare}
}

// g8RemoteRef is the sha of a branch on the bare remote, or "" if absent.
func g8RemoteRef(t *testing.T, r g8Repo, branch string) string {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "--verify", "-q", "refs/heads/"+branch)
	cmd.Dir = r.bare
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

func g8Real(t *testing.T, p string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return real
}

// g8FakeGitHub accepts pull requests (approve may open one per repo) and
// counts them; a refused approve must open none.
type g8FakeGitHub struct {
	mu  sync.Mutex
	prs []string // "<owner>/<repo>"
}

func g8StartGitHub(t *testing.T) *g8FakeGitHub {
	t.Helper()
	f := &g8FakeGitHub{}
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		n++
		num := n
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls") {
			f.prs = append(f.prs, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/pulls"))
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"number":`+itoa(num)+`,"html_url":"https://127.0.0.1/acme/x/pull/`+itoa(num)+`"}`)
	}))
	t.Cleanup(srv.Close)
	for _, name := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	t.Setenv("RYSH_GITHUB_API_URL", srv.URL)
	t.Setenv("RYSH_GITHUB_TOKEN", "fake-g8-token-for-tests")
	return f
}

func (f *g8FakeGitHub) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.prs)
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// g8Env is a throwaway session with an agent pane and a reviewer pane.
type g8Env struct {
	s               *daemontest.Session
	agent, reviewer string
}

func g8Start(t *testing.T) g8Env {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	s := daemontest.Fresh(t)
	s.MustSucceed(t, "##new pane")
	ids := paneIDs(t, s)
	if len(ids) < 2 {
		t.Fatalf("want two panes, got %v", ids)
	}
	return g8Env{s: s, agent: ids[0], reviewer: ids[1]}
}

func (e g8Env) from(t *testing.T, pane, command string) (string, int) {
	t.Helper()
	return e.s.CLI(t, "exec", "--session", e.s.Name, "--pane-id", pane, "--", command)
}

func (e g8Env) must(t *testing.T, pane, command string) string {
	t.Helper()
	out, code := e.from(t, pane, command)
	if code != 0 {
		t.Fatalf("%q from %s exited %d:\n%s", command, pane[:8], code, out)
	}
	return out
}

// addTask runs ##task add with --repo per repo, from the agent pane.
func (e g8Env) addTask(t *testing.T, title string, roots ...string) string {
	t.Helper()
	cmd := "##task add " + title
	for _, r := range roots {
		cmd += " --repo " + r
	}
	out := e.must(t, e.agent, cmd)
	id := g8TaskID.FindString(out)
	if id == "" {
		t.Fatalf("no task id in:\n%s", out)
	}
	return id
}

func (e g8Env) show(t *testing.T, id string) g8Task {
	t.Helper()
	out := e.must(t, e.agent, "##task show "+id+" --json")
	var task g8Task
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &task); err != nil {
		t.Fatalf("##task show --json: %v\n%s", err, out)
	}
	return task
}

// startTask claims the task from the agent pane and starts it.
func (e g8Env) startTask(t *testing.T, id string) (string, int) {
	t.Helper()
	e.must(t, e.agent, "##task claim "+id)
	return e.from(t, e.agent, "##task start "+id)
}

// worktreeOf is the recorded worktree of one repo.
func (task g8Task) worktreeOf(t *testing.T, r g8Repo) string {
	t.Helper()
	for _, w := range task.Repos {
		if g8Real(t, w.Root) == r.root && w.Worktree != "" {
			return w.Worktree
		}
	}
	t.Fatalf("task %s records no worktree for %s: %+v", task.ID, r.root, task.Repos)
	return ""
}

// review runs `##review <sub> --task <id> [rest]` from a pane. The one place
// the --task form is spelled.
func (e g8Env) review(t *testing.T, pane, sub, id, rest string) (string, int) {
	t.Helper()
	cmd := "##review " + sub + " --task " + id
	if rest != "" {
		cmd += " " + rest
	}
	return e.from(t, pane, cmd)
}

func (e g8Env) mustReview(t *testing.T, pane, sub, id, rest string) string {
	t.Helper()
	out, code := e.review(t, pane, sub, id, rest)
	if code != 0 {
		t.Fatalf("##review %s --task %s %s from %s exited %d:\n%s", sub, id, rest, pane[:8], code, out)
	}
	return out
}

// approveDone waits for the task's approve to end and returns its status.
func (e g8Env) approveDone(t *testing.T, id string) string {
	t.Helper()
	return spWaitFor(t, e.s, "##review status --task "+id, func(o string) bool {
		return strings.Contains(o, "approve: done") || strings.Contains(o, "approve: failed")
	})
}

// planToken reads plan_token from an approve plan.
func g8PlanToken(t *testing.T, out string) string {
	t.Helper()
	for _, ln := range strings.Split(out, "\n") {
		if f := strings.Fields(ln); len(f) == 2 && f[0] == "plan_token" {
			return f[1]
		}
	}
	t.Fatalf("no plan_token in:\n%s", out)
	return ""
}

// hasLineWith reports whether one line of out holds every word.
func hasLineWith(out string, words ...string) bool {
	for _, ln := range strings.Split(out, "\n") {
		all := true
		for _, w := range words {
			if !strings.Contains(ln, w) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

func g8WorktreeCount(t *testing.T, root string) int {
	t.Helper()
	return strings.Count(g8Git(t, root, "worktree", "list", "--porcelain"), "worktree ")
}

// Contract 1-4 over two repos: record, start (idempotent), one review with
// repo-tagged files and comments, approve refused (nothing pushed) on a
// plan-stage failure and on a stale plan, then approve of both.
func TestMultiRepoTaskThroughTheDaemon(t *testing.T) {
	gh := g8StartGitHub(t)
	tmp := t.TempDir()
	alpha := g8NewRepo(t, tmp, "alpha", "a.go", "package a\n\nvar X = 1\n")
	beta := g8NewRepo(t, tmp, "beta", "b.go", "package b\n\nvar Y = 1\n")
	e := g8Start(t)

	// 1. The task records both repo roots.
	id := e.addTask(t, "G8 two repo change", alpha.root, beta.root)
	task := e.show(t, id)
	if len(task.Repos) != 2 || g8Real(t, task.Repos[0].Root) != alpha.root || g8Real(t, task.Repos[1].Root) != beta.root {
		t.Fatalf("task %s records repos %+v, want roots [%s %s]", id, task.Repos, alpha.root, beta.root)
	}
	if task.started() != 0 {
		t.Fatalf("task %s has worktrees before start: %+v", id, task.Repos)
	}

	// 2. Start: the claimant's only; a worktree per repo on task/<id>,
	// recorded on the task.
	branch := "task/" + id
	if out, code := e.from(t, e.reviewer, "##task start "+id); code == 0 {
		t.Errorf("a pane that does not hold the task started it:\n%s", out)
	}
	if out, code := e.startTask(t, id); code != 0 {
		t.Fatalf("##task start (exit %d):\n%s", code, out)
	}
	task = e.show(t, id)
	if task.started() != 2 {
		t.Fatalf("task %s records %d worktrees, want 2: %+v", id, task.started(), task.Repos)
	}
	wt := map[string]string{}
	for _, r := range []g8Repo{alpha, beta} {
		p := task.worktreeOf(t, r)
		if want := worktree.Dir(r.root, branch); g8Real(t, p) != g8Real(t, want) {
			t.Errorf("%s worktree at %s, want %s", r.name, p, want)
		}
		if got := g8Git(t, p, "rev-parse", "--abbrev-ref", "HEAD"); got != branch {
			t.Errorf("%s worktree is on %q, want %q", r.name, got, branch)
		}
		common := g8Git(t, p, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if g8Real(t, common) != filepath.Join(r.root, ".git") {
			t.Errorf("%s worktree belongs to %s, want %s/.git", r.name, common, r.root)
		}
		for _, w := range task.Repos {
			if g8Real(t, w.Root) == r.root && (w.Branch != branch || w.Base == "") {
				t.Errorf("%s recorded branch %q base %q, want branch %q and a base", r.name, w.Branch, w.Base, branch)
			}
		}
		wt[r.name] = p
	}
	// A second start is a no-op.
	before := []int{g8WorktreeCount(t, alpha.root), g8WorktreeCount(t, beta.root)}
	if out, code := e.from(t, e.agent, "##task start "+id); code != 0 {
		t.Fatalf("second ##task start (exit %d):\n%s", code, out)
	}
	if after := []int{g8WorktreeCount(t, alpha.root), g8WorktreeCount(t, beta.root)}; after[0] != before[0] || after[1] != before[1] {
		t.Errorf("a second start changed the worktrees: %v -> %v", before, after)
	}
	if again := e.show(t, id); again.started() != 2 || again.worktreeOf(t, alpha) != wt["alpha"] || again.worktreeOf(t, beta) != wt["beta"] {
		t.Errorf("a second start changed the record: %+v", again.Repos)
	}

	// The agent works in both.
	_ = os.WriteFile(filepath.Join(wt["alpha"], "a.go"), []byte("package a\n\nvar X = 2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wt["beta"], "b.go"), []byte("package b\n\nvar Y = 2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wt["beta"], "c.go"), []byte("package b\n\nvar Z = 3\n"), 0o644)

	// 3. One review over both worktrees, each file and comment tagged.
	out := e.mustReview(t, e.reviewer, "diff", id, "")
	for _, want := range [][]string{{"alpha", "a.go"}, {"beta", "b.go"}, {"beta", "c.go"}} {
		if !hasLineWith(out, want...) {
			t.Errorf("##review diff --task: no line with %v:\n%s", want, out)
		}
	}
	if hasLineWith(out, "alpha", "b.go") || hasLineWith(out, "beta", "a.go") {
		t.Errorf("##review diff --task tags a file with the wrong repo:\n%s", out)
	}
	e.mustReview(t, e.reviewer, "comment", id, "alpha:a.go:3 why two now")
	e.mustReview(t, e.reviewer, "comment", id, "beta:c.go:3 new file ok")
	out = e.mustReview(t, e.agent, "comments", id, "")
	if !hasLineWith(out, "alpha", "a.go:3") || !hasLineWith(out, "beta", "c.go:3") {
		t.Errorf("##review comments --task: comments are not tagged with their repo:\n%s", out)
	}
	if !strings.Contains(out, "why two now") || !strings.Contains(out, "new file ok") {
		t.Errorf("##review comments --task misses a comment:\n%s", out)
	}
	// The task's holder does not review or approve its own work.
	if out, code := e.review(t, e.agent, "comment", id, "alpha:a.go:3 lgtm"); code == 0 {
		t.Errorf("the task's own pane wrote a comment on its review:\n%s", out)
	}
	if out, code := e.review(t, e.agent, "approve", id, "Ship it"); code == 0 || !strings.Contains(out, "own review") {
		t.Errorf("the task's own pane approved its review (exit %d):\n%s", code, out)
	}

	heads := map[string]string{"alpha": g8Git(t, wt["alpha"], "rev-parse", "HEAD"), "beta": g8Git(t, wt["beta"], "rev-parse", "HEAD")}
	nothingPushed := func(when string) {
		t.Helper()
		for _, r := range []g8Repo{alpha, beta} {
			if got := g8RemoteRef(t, r, branch); got != "" {
				t.Errorf("%s: %s's remote got %s at %s", when, r.name, branch, got)
			}
			if got := g8Git(t, wt[r.name], "rev-parse", "HEAD"); got != heads[r.name] {
				t.Errorf("%s: %s was committed (HEAD %s, was %s)", when, r.name, got, heads[r.name])
			}
		}
		if n := gh.count(); n != 0 {
			t.Errorf("%s: %d pull request(s) opened", when, n)
		}
	}

	// 4a. Plan stage refuses one repo (a secret-looking file in beta): no
	// plan, nothing committed or pushed in either.
	_ = os.WriteFile(filepath.Join(wt["beta"], ".env"), []byte("NOT_A_SECRET=1\n"), 0o600)
	out, code := e.review(t, e.reviewer, "approve", id, "Ship it")
	if code == 0 || !strings.Contains(out, "secret-looking") || strings.Contains(out, "plan_token") {
		t.Errorf("approve planned over a secret-looking file in beta (exit %d):\n%s", code, out)
	}
	nothingPushed("plan refused")
	_ = os.Remove(filepath.Join(wt["beta"], ".env"))

	// 4b. A stale plan (alpha changed after the plan): nothing in either.
	out = e.mustReview(t, e.reviewer, "approve", id, "Ship it")
	if !strings.Contains(out, "nothing done yet") || !hasLineWith(out, "alpha") || !hasLineWith(out, "beta") {
		t.Fatalf("the approve plan does not cover both repos:\n%s", out)
	}
	stale := g8PlanToken(t, out)
	_ = os.WriteFile(filepath.Join(wt["alpha"], "a.go"), []byte("package a\n\nvar X = 22\n"), 0o644)
	out, code = e.review(t, e.reviewer, "approve", id, "--plan-token "+stale+" Ship it")
	if code == 0 && !strings.Contains(out, "plan again") {
		status := e.approveDone(t, id)
		if !strings.Contains(status, "plan again") && !strings.Contains(status, "changed") {
			t.Errorf("a stale plan was approved:\n%s\n%s", out, status)
		}
	}
	nothingPushed("stale plan")

	// 4c. Approve both: each remote gets its worktree's commit.
	token := g8PlanToken(t, e.mustReview(t, e.reviewer, "approve", id, "Ship it"))
	e.mustReview(t, e.reviewer, "approve", id, "--plan-token "+token+" Ship it")
	status := e.approveDone(t, id)
	if !strings.Contains(status, "approve: done") {
		t.Fatalf("approve --task did not finish well:\n%s", status)
	}
	for _, r := range []g8Repo{alpha, beta} {
		head := g8Git(t, wt[r.name], "rev-parse", "HEAD")
		if head == heads[r.name] {
			t.Errorf("%s: nothing was committed", r.name)
		}
		if got := g8RemoteRef(t, r, branch); got != head {
			t.Errorf("%s: remote %s is %q, the worktree's HEAD %s", r.name, branch, got, head)
		}
		if msg := g8Git(t, wt[r.name], "log", "-1", "--format=%s"); msg != "Ship it" {
			t.Errorf("%s: commit message %q", r.name, msg)
		}
		if g8Git(t, wt[r.name], "status", "--porcelain") != "" {
			t.Errorf("%s: the worktree is not clean after approve", r.name)
		}
	}
}

// Contract 2: a repo that is not a git repo at start refuses the whole start,
// and no worktree is made in the other repo.
func TestMultiRepoTaskStartRefusesANonRepo(t *testing.T) {
	tmp := t.TempDir()
	alpha := g8NewRepo(t, tmp, "alpha", "a.go", "package a\n")
	gamma := g8NewRepo(t, tmp, "gamma", "g.go", "package g\n")
	e := g8Start(t)
	id := e.addTask(t, "G8 start refuses", alpha.root, gamma.root)
	if task := e.show(t, id); len(task.Repos) != 2 {
		t.Fatalf("task %s records repos %+v, want alpha and gamma", id, task.Repos)
	}
	// gamma stops being a repo between add and start.
	if err := os.Rename(filepath.Join(gamma.root, ".git"), filepath.Join(tmp, "gamma.git-moved")); err != nil {
		t.Fatal(err)
	}
	if out, code := e.startTask(t, id); code == 0 || !strings.Contains(out, "gamma") {
		t.Errorf("##task start over a non-repo: want a refusal naming gamma (exit %d):\n%s", code, out)
	}
	if n := g8WorktreeCount(t, alpha.root); n != 1 {
		t.Errorf("alpha has %d worktrees after a refused start, want 1 (its own)", n)
	}
	if _, err := os.Stat(worktree.Dir(alpha.root, "task/"+id)); !os.IsNotExist(err) {
		t.Errorf("a refused start left %s (%v)", worktree.Dir(alpha.root, "task/"+id), err)
	}
	if task := e.show(t, id); task.started() != 0 {
		t.Errorf("a refused start recorded worktrees: %+v", task.Repos)
	}
}

// Contract 4, push stage: beta's remote refuses the push after the plan and
// both commits. A push that went out cannot be undone, so approve reports
// each repo as it is: the status line of every repo matches its remote.
func TestMultiRepoTaskApproveReportsPushFailurePerRepo(t *testing.T) {
	g8StartGitHub(t)
	tmp := t.TempDir()
	alpha := g8NewRepo(t, tmp, "alpha", "a.go", "package a\n\nvar X = 1\n")
	beta := g8NewRepo(t, tmp, "beta", "b.go", "package b\n\nvar Y = 1\n")
	e := g8Start(t)
	id := e.addTask(t, "G8 push fails in one", alpha.root, beta.root)
	branch := "task/" + id
	if out, code := e.startTask(t, id); code != 0 {
		t.Fatalf("##task start (exit %d):\n%s", code, out)
	}
	task := e.show(t, id)
	wa, wb := task.worktreeOf(t, alpha), task.worktreeOf(t, beta)
	_ = os.WriteFile(filepath.Join(wa, "a.go"), []byte("package a\n\nvar X = 2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wb, "b.go"), []byte("package b\n\nvar Y = 2\n"), 0o644)

	token := g8PlanToken(t, e.mustReview(t, e.reviewer, "approve", id, "Ship it"))
	// beta's remote turns read-only after the plan: its push fails, nothing
	// the plan token covers changed.
	g8ChmodTree(t, beta.bare, false)
	t.Cleanup(func() { g8ChmodTree(t, beta.bare, true) })
	e.mustReview(t, e.reviewer, "approve", id, "--plan-token "+token+" Ship it")
	status := e.approveDone(t, id)
	if !strings.Contains(status, "approve: failed") {
		t.Errorf("a failed push in beta is not reported as a failed approve:\n%s", status)
	}
	if g8RemoteRef(t, beta, branch) != "" {
		t.Errorf("beta's read-only remote got %s", branch)
	}
	if !hasLineWith(status, "beta", "not pushed") {
		t.Errorf("no per-repo 'not pushed' line for beta:\n%s", status)
	}
	// alpha's report matches alpha's remote, whichever order the pushes ran.
	if g8RemoteRef(t, alpha, branch) != "" {
		if !hasLineWith(status, "alpha", "pushed") || hasLineWith(status, "alpha", "not pushed") {
			t.Errorf("alpha's remote has %s, but the report does not say pushed:\n%s", branch, status)
		}
	} else if !hasLineWith(status, "alpha", "not pushed") {
		t.Errorf("alpha was not pushed, but the report does not say so:\n%s", status)
	}
}

// g8ChmodTree makes a directory tree read-only (writable=false) or writable
// again for its owner.
func g8ChmodTree(t *testing.T, root string, writable bool) {
	t.Helper()
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		mode := info.Mode().Perm()
		if writable {
			mode |= 0o200
		} else {
			mode &^= 0o222
		}
		_ = os.Chmod(p, mode)
		return nil
	})
}
