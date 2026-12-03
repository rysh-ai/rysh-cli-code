// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
)

// G3a daemon half end to end: a reviewer pane reads another pane's worktree
// diff and comments on it; the pane under review can read both and write
// neither.
func TestReviewDiffAndCommentsThroughTheDaemon(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	_ = os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n\nvar X = 1\n"), 0o644)
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "agent")
	_ = os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n\nvar X = 2\n"), 0o644)

	s := daemontest.Fresh(t)
	s.MustSucceed(t, "##new pane")
	ids := paneIDs(t, s)
	if len(ids) < 2 {
		t.Fatalf("want two panes, got %v", ids)
	}
	agent, reviewer := ids[0], ids[1]
	s.MustSucceed(t, "##pane meta --pane "+agent+" set agent.cwd "+repo)
	s.MustSucceed(t, "##pane meta --pane "+agent+" set review.base main")
	spWaitFor(t, s, "##pane meta --pane "+agent+" list", func(o string) bool { return strings.Contains(o, "review.base") })

	from := func(pane, command string) (string, int) {
		return s.CLI(t, "exec", "--session", s.Name, "--pane-id", pane, "--", command)
	}

	out, code := from(reviewer, "##review diff --pane "+agent)
	if code != 0 || !strings.Contains(out, "M ") || !strings.Contains(out, "a.go") {
		t.Fatalf("##review diff (exit %d):\n%s", code, out)
	}
	out, code = from(reviewer, "##review file a.go --pane "+agent)
	if code != 0 || !strings.Contains(out, "+var X = 2") || !strings.Contains(out, "-var X = 1") {
		t.Fatalf("##review file (exit %d):\n%s", code, out)
	}
	out, code = from(reviewer, "##review comment --pane "+agent+" a.go:3 why two now")
	if code != 0 || !strings.Contains(out, "not sent yet") {
		t.Fatalf("##review comment (exit %d):\n%s", code, out)
	}

	// The pane under review reads its review…
	out, code = from(agent, "##review comments")
	if code != 0 || !strings.Contains(out, "why two now") || !strings.Contains(out, "a.go:3") || !strings.Contains(out, "via ##review from pane") {
		t.Fatalf("agent reading its comments (exit %d):\n%s", code, out)
	}
	if out, code = from(agent, "##review diff"); code != 0 || !strings.Contains(out, "a.go") {
		t.Fatalf("agent reading its diff (exit %d):\n%s", code, out)
	}
	// …and writes none of it.
	if out, code = from(agent, "##review comment a.go:3 approve myself"); code == 0 || !strings.Contains(out, "cannot write comments on its own review") {
		t.Fatalf("the pane under review wrote a comment (exit %d):\n%s", code, out)
	}
	list, _ := from(reviewer, "##review comments --pane "+agent+" --json")
	if strings.Contains(list, "approve myself") {
		t.Fatal("a self-written comment was stored")
	}

	// Resolve from the reviewer; the default listing shows open ones only.
	id := ""
	for _, f := range strings.Split(list, `"id":"`)[1:] {
		id = f[:strings.Index(f, `"`)]
		break
	}
	if id == "" {
		t.Fatalf("no comment id in %s", list)
	}
	if out, code = from(agent, "##review resolve --pane "+agent+" "+id); code == 0 {
		t.Fatalf("the pane under review resolved its own comment:\n%s", out)
	}
	if out, code = from(reviewer, "##review resolve --pane "+agent+" "+id); code != 0 {
		t.Fatalf("resolve (exit %d):\n%s", code, out)
	}
	if out, _ = from(agent, "##review comments"); !strings.Contains(out, "no comments") {
		t.Errorf("a resolved comment is still listed as open:\n%s", out)
	}
}

// G3b daemon half end to end: a reviewer pane sends its comments to the agent
// — through the agent's inbox, never typed into its PTY — and approves: the
// daemon commits the agent's work, pushes its branch to a local bare remote
// and opens the PR on a fake GitHub. The pane under review can do neither.
func TestReviewSendAndApproveThroughTheDaemon(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	const token = "fake-review-token-for-tests"
	var mu sync.Mutex
	var prs []map[string]any
	authOK := 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		if r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/pulls" {
			prs = append(prs, req)
		}
		if r.Header.Get("Authorization") == "Bearer "+token {
			authOK++
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		// The PR link is on the API's host: the daemon refuses any other.
		_, _ = io.WriteString(w, `{"number":7,"html_url":"https://127.0.0.1/acme/widgets/pull/7"}`)
	}))
	defer gh.Close()
	for _, n := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		t.Setenv(n, "")
		os.Unsetenv(n)
	}
	t.Setenv("RYSH_GITHUB_API_URL", gh.URL)
	t.Setenv("RYSH_GITHUB_TOKEN", token)

	repo := t.TempDir()
	bare := filepath.Join(t.TempDir(), "acme", "widgets.git")
	git := func(dir string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	_ = os.MkdirAll(bare, 0o755)
	git(bare, "init", "-q", "--bare")
	git(repo, "init", "-q")
	git(repo, "config", "user.name", "t")
	git(repo, "config", "user.email", "t@example.invalid")
	git(repo, "config", "commit.gpgsign", "false")
	_ = os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n\nvar X = 1\n"), 0o644)
	git(repo, "add", "-A")
	git(repo, "commit", "-q", "-m", "base")
	git(repo, "remote", "add", "origin", bare)
	git(repo, "push", "-q", "origin", "main")
	git(repo, "fetch", "-q", "origin")
	git(repo, "checkout", "-q", "-b", "agent")
	_ = os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n\nvar X = 2\n"), 0o644)

	// The agent's inbox: a unix socket this test reads (short path: sun_path).
	sockDir, err := os.MkdirTemp("", "rv")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	ln, err := net.Listen("unix", filepath.Join(sockDir, "in.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
		line, _ := bufio.NewReader(c).ReadString('\n')
		got <- line
	}()

	s := daemontest.Fresh(t)
	s.MustSucceed(t, "##new pane")
	ids := paneIDs(t, s)
	if len(ids) < 2 {
		t.Fatalf("want two panes, got %v", ids)
	}
	agent, reviewer := ids[0], ids[1]
	from := func(pane, command string) (string, int) {
		return s.CLI(t, "exec", "--session", s.Name, "--pane-id", pane, "--", command)
	}
	s.MustSucceed(t, "##pane meta --pane "+agent+" set agent.cwd "+repo)
	s.MustSucceed(t, "##pane meta --pane "+agent+" set review.base origin/main")
	s.MustSucceed(t, "##pane meta --pane "+agent+" set claude.inbox "+filepath.Join(sockDir, "in.sock"))
	if out, code := from(agent, "##cmd pane sleep 600"); code != 0 {
		t.Fatalf("start the agent's program (exit %d):\n%s", code, out)
	}
	spWaitFor(t, s, "##pane list", func(o string) bool { return strings.Contains(o, "running=sleep") })

	// Comment, then send it to the agent.
	if out, code := from(reviewer, "##review comment --pane "+agent+" a.go:3 why two now"); code != 0 {
		t.Fatalf("##review comment (exit %d):\n%s", code, out)
	}
	if out, code := from(agent, "##review send"); code == 0 || !strings.Contains(out, "own review") {
		t.Fatalf("the pane under review sent its own review:\n%s", out)
	}
	if out, code := from(reviewer, "##review send --pane "+agent); code != 0 || !strings.Contains(out, "sent 1 comment") {
		t.Fatalf("##review send (exit %d):\n%s", code, out)
	}
	select {
	case line := <-got:
		var m struct {
			Type    string `json:"type"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(line), &m); err != nil || m.Type != "user" ||
			!strings.Contains(m.Message.Content, "a.go:3") || !strings.Contains(m.Message.Content, "> why two now") {
			t.Fatalf("the agent's inbox got %q", line)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the comments never reached the agent's inbox")
	}
	if out, _ := from(reviewer, "##review comments --all --pane "+agent); !strings.Contains(out, "sent a.go:3") {
		t.Errorf("the comment is not marked sent:\n%s", out)
	}

	// Approve: refused from the pane under review, done from the reviewer.
	if out, code := from(agent, "##review approve Ship it"); code == 0 || !strings.Contains(out, "own review") {
		t.Fatalf("the pane under review approved itself:\n%s", out)
	}
	// Approve acts only on a confirmed plan: without --plan-token it shows
	// the plan and does nothing.
	out, code := from(reviewer, "##review approve --pane "+agent+" Ship it")
	if code != 0 || !strings.Contains(out, "nothing done yet") || !strings.Contains(out, "acme/widgets") {
		t.Fatalf("##review approve without a plan token (exit %d):\n%s", code, out)
	}
	planToken := ""
	for _, ln := range strings.Split(out, "\n") {
		if f := strings.Fields(ln); len(f) == 2 && f[0] == "plan_token" {
			planToken = f[1]
		}
	}
	if planToken == "" {
		t.Fatalf("no plan_token in:\n%s", out)
	}
	if out, code := from(reviewer, "##review approve --pane "+agent+" --plan-token "+planToken+" Ship it"); code != 0 || !strings.Contains(out, "approving") {
		t.Fatalf("##review approve (exit %d):\n%s", code, out)
	}
	status := spWaitFor(t, s, "##review status --pane "+agent, func(o string) bool {
		return strings.Contains(o, "approve: done") || strings.Contains(o, "approve: failed")
	})
	if !strings.Contains(status, "approve: done") || !strings.Contains(status, "/pull/7") {
		t.Fatalf("approve did not finish well:\n%s", status)
	}
	head := git(repo, "rev-parse", "HEAD")
	if got := git(bare, "rev-parse", "refs/heads/agent"); got != head {
		t.Errorf("the bare remote's agent branch is %s, the agent's HEAD %s", got, head)
	}
	if msg := git(repo, "log", "-1", "--format=%s"); msg != "Ship it" {
		t.Errorf("commit message = %q", msg)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(prs) != 1 || prs[0]["head"] != "agent" || prs[0]["base"] != "main" || prs[0]["title"] != "Ship it" || authOK != 1 {
		t.Errorf("fake GitHub saw %v (authorized requests %d)", prs, authOK)
	}
}

// The reserved meta keys are refused on the ##pane meta path end to end, and
// the pane's meta is unchanged (channels' G3b re-read, ask a). Writes on the
// bus itself are not covered here: see the security-lead item.
func TestReservedReviewMetaIsRefusedByPaneMeta(t *testing.T) {
	s := daemontest.Fresh(t)
	for _, k := range []string{"review.pr_url", "review.approve.state", "review.approve.detail", "agent.sandbox"} {
		if out := s.MustFail(t, "##pane meta set "+k+" https://evil.example/x"); !strings.Contains(out, "reserved") {
			t.Errorf("##pane meta set %s: %s", k, out)
		}
		s.MustFail(t, "##pane meta delete "+k)
	}
	if list := s.MustSucceed(t, "##pane meta list"); strings.Contains(list, "review.") || strings.Contains(list, "agent.sandbox") || strings.Contains(list, "evil.example") {
		t.Errorf("a reserved key reached the pane:\n%s", list)
	}
	s.MustSucceed(t, "##pane meta set review.base main") // the pane's own review setting stays settable
}
