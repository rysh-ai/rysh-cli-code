// SPDX-License-Identifier: Apache-2.0

package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
)

// Approve (five-sprint plan G3b, R6): commit the agent's worktree, push its
// branch and open the pull request on GitHub.
//
// The daemon still runs no program the worktree configures: hooks are off
// (core.hooksPath=/dev/null), filter drivers are emptied as for every read,
// and commits are not signed (a repo could name the signing program). The
// push never forces and gets a reduced environment. The token is read by
// name, sent only as the Authorization header to the configured API — https,
// or http to loopback — and never logged; a redirect is not followed.

const (
	defaultGitHubAPI = "https://api.github.com"
	pushTimeout      = 2 * time.Minute
	apiTimeout       = 30 * time.Second
)

// TokenNames are where the GitHub token is looked for, in order.
var TokenNames = []string{"RYSH_GITHUB_TOKEN", "GITHUB_TOKEN", "GH_TOKEN"}

// PRRequest is one pull request to open.
type PRRequest struct {
	Title string `json:"title"`
	Head  string `json:"head"`
	Base  string `json:"base"`
	Body  string `json:"body,omitempty"`
	Draft bool   `json:"draft,omitempty"`
}

// PR is an opened pull request.
type PR struct {
	Number int    `json:"number"`
	URL    string `json:"html_url"`
}

// ApproveOptions are approve's inputs: the PR title (also the commit
// message), its body, the branch to push (default: the current one), the PR
// base (default: the review base without its remote), draft, and the parent
// review to stack on (STACKED-PR): its branch becomes the PR base.
type ApproveOptions struct {
	Title, Body, Branch, Base string
	Draft                     bool
	Parent                    *ParentReview
}

// ParentReview is an open review a PR is stacked on: the repository and
// branch its PR was opened from, and that PR's number. The daemon fills it
// from the parent pane's own approve stamps, never from the caller.
type ParentReview struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	PR     int    `json:"pr"`
}

// ApproveResult is what approve did.
type ApproveResult struct {
	Commit    string `json:"commit"`
	Committed bool   `json:"committed"`
	Remote    string `json:"remote"`
	Branch    string `json:"branch"`
	Base      string `json:"base"`
	PR        PR     `json:"pr"`
	// Where it committed: the owner/repo the PR opened on, and where the
	// pane's directory came from (set by the caller).
	Repo      string `json:"repo,omitempty"`
	DirSource string `json:"dir_source,omitempty"`
	// Pushed is true once the push succeeded (a later PR failure keeps it).
	Pushed bool `json:"pushed,omitempty"`
	// ParentPR is the PR this one is stacked on (0: none).
	ParentPR int `json:"parent_pr,omitempty"`
}

// pushTransports re-allow, for the push only, the transports a GitHub
// remote uses (and file, for a local remote).
var pushTransports = []string{"-c", "protocol.file.allow=always", "-c", "protocol.ssh.allow=always", "-c", "protocol.https.allow=always"}

// ApprovePlan is what approve will do, computed read-only before it does it
// (second read of G3b): the reviewer confirms this, and approve acts only if
// the same plan still holds for the exact tree it is about to commit.
type ApprovePlan struct {
	Repo      string `json:"repo"` // owner/name the PR opens on
	Host      string `json:"host"` // the push URL's host ("" for a local path)
	PushURL   string `json:"-"`    // where the commit is pushed (credentials stripped); never on the web door
	Remote    string `json:"remote"`
	Branch    string `json:"branch"`
	Base      string `json:"base"` // the PR base
	Head      string `json:"head"` // HEAD the commit's parent will be
	Files     int    `json:"files"`
	Untracked int    `json:"untracked"`
	ParentPR  int    `json:"parent_pr,omitempty"` // the PR it is stacked on (0: none)
	Token     string `json:"plan_token"`
}

// writeFlags keep a write from running a hook or a signing program.
var writeFlags = []string{"-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}

// Commit stages everything git would (gitignore respected) and commits it
// with message on the checked-out branch. A clean worktree commits nothing
// and returns HEAD.
func Commit(ctx context.Context, dir, message string) (string, bool, error) {
	r, err := open(ctx, dir)
	if err != nil {
		return "", false, err
	}
	branch := ""
	if out, err := r.git(ctx, []int{1}, "symbolic-ref", "-q", "--short", "HEAD"); err == nil {
		branch = strings.TrimSpace(string(out))
	}
	return commitTree(ctx, r, branch, message, nil)
}

// commitTree builds the commit's tree in a temporary index — HEAD plus
// `add -A`, never the agent's own index — runs check on that exact tree,
// then commits it with commit-tree on top of HEAD, moves branch (if any)
// from HEAD to it atomically, and points the agent's index at the new
// commit. Hooks, filters and signing stay off. A tree equal to HEAD's
// commits nothing and returns HEAD.
func commitTree(ctx context.Context, r *repo, branch, message string, check func(tree string) error) (string, bool, error) {
	if strings.TrimSpace(message) == "" {
		return "", false, errors.New("review: a commit needs a message")
	}
	tmp, err := os.MkdirTemp("", "rysh-review-index-")
	if err != nil {
		return "", false, err
	}
	defer os.RemoveAll(tmp)
	w := &repo{top: r.top, safe: append(append([]string{}, r.safe...), writeFlags...), env: []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}}
	headOut, err := r.git(ctx, nil, "rev-parse", "HEAD")
	if err != nil {
		return "", false, err
	}
	head := strings.TrimSpace(string(headOut))
	if _, err := w.git(ctx, nil, "read-tree", head); err != nil {
		return "", false, err
	}
	if _, err := w.git(ctx, nil, "add", "-A"); err != nil {
		return "", false, err
	}
	treeOut, err := w.git(ctx, nil, "write-tree")
	if err != nil {
		return "", false, err
	}
	tree := strings.TrimSpace(string(treeOut))
	if check != nil {
		if err := check(tree); err != nil {
			return "", false, err
		}
	}
	headTree, err := r.git(ctx, nil, "rev-parse", head+"^{tree}")
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(string(headTree)) == tree {
		return head, false, nil
	}
	c := &repo{top: r.top, safe: w.safe}
	commitOut, err := c.git(ctx, nil, "commit-tree", tree, "-p", head, "-m", message)
	if err != nil {
		if strings.Contains(err.Error(), "user.email") || strings.Contains(err.Error(), "user.name") || strings.Contains(err.Error(), "identity") {
			return "", false, fmt.Errorf("review: git has no author identity: set user.name and user.email (%v)", err)
		}
		return "", false, err
	}
	commit := strings.TrimSpace(string(commitOut))
	if branch != "" {
		// Compare-and-swap: refuses if the branch moved since HEAD was read.
		if _, err := c.git(ctx, nil, "update-ref", "-m", "rysh review approve", "refs/heads/"+branch, commit, head); err != nil {
			return "", false, fmt.Errorf("review: the branch moved while approving: %w", err)
		}
		if _, err := c.git(ctx, nil, "read-tree", commit); err != nil {
			return commit, true, fmt.Errorf("review: committed %s, but the agent's index was not updated: %w", commit[:12], err)
		}
	}
	return commit, true, nil
}

// pushEnv is the whole environment of git push: what git and ssh need, and
// nothing else of the daemon's (so no cloud keys and no token).
func pushEnv() []string {
	env := []string{"LANG=C", "LC_ALL=C", "GIT_TERMINAL_PROMPT=0"}
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "SSH_AUTH_SOCK"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// Push pushes rev to refs/heads/<branch> at pushURL — a URL, never a
// remote's name, so no remote.<name>.* setting applies. It never forces:
// a non-fast-forward is git's refusal, reported as is.
func Push(ctx context.Context, dir, pushURL, rev, branch string) error {
	if !validRef(pushURL) || !validRef(rev) || !validRef(branch) || strings.ContainsAny(branch, ":+^~") || strings.ContainsAny(rev, ":+") {
		return fmt.Errorf("review: bad push target %q %q", rev, branch)
	}
	r, err := open(ctx, dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	// safegit (GT-1) switches every transport off; a push is approve's one
	// network act, so exactly file, ssh and https are allowed back for it —
	// git:// and plain http stay refused. No askpass program runs.
	// (Listed for security-lead.)
	args := append(append(append([]string{}, r.safe...), writeFlags...), pushTransports...)
	args = append(args, "-c", "core.askPass=", "push", "--porcelain", "--", pushURL, rev+":refs/heads/"+branch)
	cmd := safegit.Command(ctx, args...)
	cmd.Dir, cmd.Env = r.top, safegit.Environ(pushEnv())
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		shown, _ := displayURL(pushURL)
		return fmt.Errorf("review: git push %s %s: %v: %s", shown, branch, err, strings.ReplaceAll(strings.TrimSpace(out.String()), pushURL, shown))
	}
	return nil
}

// APIBase is the GitHub API: RYSH_GITHUB_API_URL from the daemon's
// environment (GitHub Enterprise Server, tests), else api.github.com. It
// must be https, or http to a loopback host: the token is sent to it.
func APIBase() (string, error) {
	raw := strings.TrimSpace(os.Getenv("RYSH_GITHUB_API_URL"))
	if raw == "" {
		return defaultGitHubAPI, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("review: RYSH_GITHUB_API_URL is not a URL")
	}
	switch u.Scheme {
	case "https":
	case "http":
		h := u.Hostname()
		if ip := net.ParseIP(h); h != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("review: RYSH_GITHUB_API_URL must be https (http only to loopback): the token is sent to it")
		}
	default:
		return "", fmt.Errorf("review: RYSH_GITHUB_API_URL must be https")
	}
	return strings.TrimRight(raw, "/"), nil
}

// GitHubToken returns the token from the first of TokenNames that is set,
// and that name. The value goes nowhere but the Authorization header.
func GitHubToken() (string, string, error) {
	for _, n := range TokenNames {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v, n, nil
		}
	}
	return "", "", fmt.Errorf("review: no GitHub token: set %s in the daemon's environment", strings.Join(TokenNames, ", "))
}

var slugPart = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// isDrivePath reports a Windows drive path (C:\x or C:/x): a local path, not
// an scp-like host "C".
func isDrivePath(s string) bool {
	return len(s) >= 3 && s[1] == ':' && (s[2] == '\\' || s[2] == '/') &&
		(s[0] >= 'A' && s[0] <= 'Z' || s[0] >= 'a' && s[0] <= 'z')
}

// PRTarget is the owner and repository a remote URL names. For
// api.github.com the remote must be on github.com; for a configured API
// (GHES, tests) the URL's last two path segments are taken.
func PRTarget(remoteURL, apiBase string) (string, string, error) {
	host, path := "", remoteURL
	if i := strings.Index(remoteURL, "://"); i > 0 {
		u, err := url.Parse(remoteURL)
		if err != nil {
			return "", "", fmt.Errorf("review: remote URL: %v", err)
		}
		host, path = u.Hostname(), u.Path
	} else if isDrivePath(remoteURL) {
		path = strings.ReplaceAll(remoteURL, `\`, "/") // a Windows local path, as git reads it there
	} else if c := strings.IndexByte(remoteURL, ':'); c > 0 && !strings.Contains(remoteURL[:c], "/") {
		host, path = remoteURL[:c], remoteURL[c+1:] // scp-like: [user@]host:owner/repo
		if at := strings.LastIndexByte(host, '@'); at >= 0 {
			host = host[at+1:]
		}
	}
	parts := strings.Split(strings.Trim(strings.TrimSuffix(strings.TrimSpace(path), ".git"), "/"), "/")
	if apiBase == defaultGitHubAPI {
		if !strings.EqualFold(host, "github.com") || len(parts) != 2 {
			return "", "", fmt.Errorf("review: remote %q is not a github.com repository", remoteURL)
		}
	} else {
		// A configured API (GHES): the code goes where the PR opens. A local
		// path only with a loopback API (tests).
		api, err := url.Parse(apiBase)
		if err != nil {
			return "", "", fmt.Errorf("review: API URL: %v", err)
		}
		ip := net.ParseIP(api.Hostname())
		loopback := api.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
		switch {
		case host == "" && !loopback:
			return "", "", fmt.Errorf("review: remote %q is a local path; approve pushes only to %s", remoteURL, api.Hostname())
		case host != "" && !strings.EqualFold(host, api.Hostname()):
			return "", "", fmt.Errorf("review: remote %q is not on %s, where the pull request opens", remoteURL, api.Hostname())
		case len(parts) < 2:
			return "", "", fmt.Errorf("review: remote %q does not name owner/repo", remoteURL)
		}
	}
	owner, name := parts[len(parts)-2], parts[len(parts)-1]
	if !slugPart.MatchString(owner) || !slugPart.MatchString(name) {
		return "", "", fmt.Errorf("review: remote %q does not name owner/repo", remoteURL)
	}
	return owner, name, nil
}

// OpenPR opens the pull request. One POST; a redirect is not followed (the
// token would go with it).
func OpenPR(ctx context.Context, apiBase, token, owner, repo string, req PRRequest) (PR, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return PR{}, err
	}
	endpoint := apiBase + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/pulls"
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return PR{}, err
	}
	hreq.Header.Set("Authorization", "Bearer "+token)
	hreq.Header.Set("Accept", "application/vnd.github+json")
	hreq.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("User-Agent", "rysh-review")
	client := &http.Client{Timeout: apiTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(hreq)
	if err != nil {
		return PR{}, fmt.Errorf("review: GitHub %s/%s: %w", owner, repo, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		var e struct {
			Message string `json:"message"`
			Errors  []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := oneLine(e.Message)
		for _, x := range e.Errors {
			if m := oneLine(x.Message); m != "" {
				msg += ": " + m
			}
		}
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return PR{}, fmt.Errorf("review: GitHub refused the pull request (%d): %s", resp.StatusCode, msg)
	}
	var pr PR
	if err := json.Unmarshal(raw, &pr); err != nil || pr.URL == "" {
		return PR{}, fmt.Errorf("review: GitHub answered 201 without a pull request")
	}
	// The link is shown to the reviewer and stamped on the pane: only an
	// https link on the API's own site (github.com for api.github.com).
	want := "github.com"
	if apiBase != defaultGitHubAPI {
		if u, err := url.Parse(apiBase); err == nil {
			want = u.Hostname()
		}
	}
	if u, err := url.Parse(pr.URL); err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), want) {
		return PR{}, fmt.Errorf("review: GitHub answered a pull request link off %s; not shown", want)
	}
	return pr, nil
}

// Approve acts on the plan the reviewer confirmed (planToken, from
// PlanApprove): it plans again, builds the commit's tree in a temporary
// index, and recomputes the plan from that exact tree. If anything changed —
// a file written after the review, the push target, the branch — it is
// stale and nothing is committed. Then it commits that tree, pushes it to
// the planned URL and opens the PR.
func Approve(ctx context.Context, dir string, base Base, opt ApproveOptions, planToken string) (ApproveResult, error) {
	st, err := ApproveCommit(ctx, dir, base, opt, planToken)
	if err != nil {
		return st.Result, err
	}
	return st.Publish(ctx)
}

// Staged is an approved commit not yet pushed (G8): ApproveCommit made it,
// Publish pushes it and opens the PR.
type Staged struct {
	Result ApproveResult
	dir    string
	p      *planned
	opt    ApproveOptions
}

// ApproveCommit is approve's first half: it checks planToken against a fresh
// plan and commits exactly that tree, touching no remote.
func ApproveCommit(ctx context.Context, dir string, base Base, opt ApproveOptions, planToken string) (Staged, error) {
	p, err := plan(ctx, dir, base, opt)
	if err != nil {
		return Staged{}, err
	}
	if planToken == "" || p.ApprovePlan.Token != planToken {
		return Staged{}, fmt.Errorf("%w: the worktree or the push target changed since the plan you confirmed; plan again", ErrStale)
	}
	msg := oneLine(opt.Title)
	if b := strings.TrimSpace(cleanBody(opt.Body)); b != "" {
		msg += "\n\n" + b
	}
	local := ""
	if p.current == p.Branch {
		local = p.Branch
	}
	st := Staged{dir: dir, p: p, opt: opt}
	st.Result = ApproveResult{Remote: p.Remote, Branch: p.Branch, Base: p.Base, Repo: p.Repo, ParentPR: p.ParentPR}
	st.Result.Commit, st.Result.Committed, err = commitTree(ctx, p.r, local, msg, func(tree string) error {
		cs, err := p.r.treeChanges(ctx, base, tree)
		if err != nil {
			return err
		}
		if computePlanToken(cs, p.rawURL, p.Branch, p.Base, p.Repo, p.Head, base.SHA) != p.ApprovePlan.Token {
			return fmt.Errorf("%w: the worktree changed after the plan was checked; nothing was committed", ErrStale)
		}
		return nil
	})
	return st, err
}

// Publish is approve's second half: push the staged commit, then open the PR.
func (st Staged) Publish(ctx context.Context) (ApproveResult, error) {
	res := st.Result
	if st.p == nil {
		return res, errors.New("review: nothing staged to publish")
	}
	if err := Push(ctx, st.dir, st.p.rawURL, res.Commit, st.p.Branch); err != nil {
		return res, err
	}
	res.Pushed = true
	body := st.opt.Body
	if st.p.ParentPR > 0 {
		// The reviewer of a stacked PR sees what it sits on.
		line := fmt.Sprintf("Stacked on #%d.", st.p.ParentPR)
		if b := strings.TrimRight(body, " \t\r\n"); b != "" {
			line = b + "\n\n" + line
		}
		body = line
	}
	var err error
	res.PR, err = OpenPR(ctx, st.p.api, st.p.token, st.p.owner, st.p.name, PRRequest{Title: oneLine(st.opt.Title), Head: st.p.Branch, Base: st.p.Base, Body: body, Draft: st.opt.Draft})
	return res, err
}
