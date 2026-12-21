// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Second read of G3b (channels, 11-13). Approve acts on a plan the reviewer
// confirmed, and only while that plan still holds for the exact tree it is
// about to commit:
//
//   - The push goes to the remote's URL, resolved once, never through the
//     remote's name; local or worktree git config that could redirect it or
//     run a program on the way (pushurl, receivepack, insteadOf, sshCommand,
//     askPass, credential helpers, proxies) refuses the plan by key.
//   - The plan token is content-based: the blob id of every path that differs
//     from the base (untracked files included), plus the push URL, branch,
//     PR base, owner/repo and HEAD. Approve builds the commit's tree in a
//     temporary index and recomputes the token from that tree; anything
//     written in between makes it stale, and nothing is committed.
//   - A change list over the review cap, or a secret-looking path, refuses.

// steeringKey matches git config keys that redirect a push or run a program
// during one. Set in the user's global config they are the user's own; set
// in the repository (local or worktree scope) they are the agent's.
var steeringKey = regexp.MustCompile(`^(remote\..+\.(pushurl|receivepack|uploadpack|proxy|vcs)|remote\.pushdefault|url\..+\.(insteadof|pushinsteadof)|core\.(sshcommand|askpass|gitproxy)|credential(\..*)?\..+|https?\..+|protocol\..+|ssh\..+|include(if\..+)?\.path)$`)

// steeringConfig lists the push-steering keys the repository itself sets.
func (r *repo) steeringConfig(ctx context.Context) ([]string, error) {
	out, err := r.git(ctx, []int{1}, "config", "--show-scope", "--get-regexp", ".")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var keys []string
	for _, line := range strings.Split(string(out), "\n") {
		scope, rest, ok := strings.Cut(line, "\t")
		if !ok || (scope != "local" && scope != "worktree") {
			continue
		}
		key := strings.ToLower(strings.Fields(rest + " ")[0])
		if steeringKey.MatchString(key) && !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys, nil
}

// secretPath reports a path approve must not commit: environment files,
// private keys, certificates and credential stores. Templates such as
// .env.example are fine.
func secretPath(p string) bool {
	lp := strings.ToLower(p)
	base := path.Base(lp)
	switch {
	case base == ".env", strings.HasPrefix(base, ".env.") && !strings.HasSuffix(base, ".example") && !strings.HasSuffix(base, ".sample") && !strings.HasSuffix(base, ".template"):
		return true
	case base == "id_rsa", base == "id_dsa", base == "id_ecdsa", base == "id_ed25519",
		base == ".npmrc", base == ".pypirc", base == ".netrc", base == ".git-credentials",
		base == "credentials.json", base == "credentials", base == ".htpasswd":
		return true
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".keystore", ".jks", ".kdbx", ".ppk"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return strings.HasPrefix(lp, ".ssh/") || strings.Contains(lp, "/.ssh/") || strings.HasPrefix(lp, ".aws/") || strings.Contains(lp, "/.aws/") || strings.HasPrefix(lp, ".gnupg/") || strings.Contains(lp, "/.gnupg/")
}

// change is one path that differs from the base: its blob id, "" if deleted.
type change struct{ path, blob string }

// blobID is git's id of a blob holding content, in the repo's object format.
func blobID(format string, content []byte) string {
	head := fmt.Sprintf("blob %d\x00", len(content))
	if format == "sha256" {
		h := sha256.New()
		h.Write([]byte(head))
		h.Write(content)
		return hex.EncodeToString(h.Sum(nil))
	}
	h := sha1.New()
	h.Write([]byte(head))
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

func (r *repo) objectFormat(ctx context.Context) string {
	out, err := r.git(ctx, nil, "rev-parse", "--show-object-format")
	if err != nil {
		return "sha1"
	}
	return strings.TrimSpace(string(out))
}

// worktreeChanges is every path of the worktree that differs from base —
// tracked changes and untracked, non-ignored files — with the blob id git
// would store for it, read-only (hash-object without -w; symlinks by their
// link text).
func (r *repo) worktreeChanges(ctx context.Context, base Base) ([]change, int, error) {
	tracked, err := r.git(ctx, nil, append(append([]string{"diff"}, diffFlags...), "--no-renames", "--ignore-submodules=all", "--name-only", "-z", base.SHA, "--")...)
	if err != nil {
		return nil, 0, err
	}
	untracked, err := r.git(ctx, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, 0, err
	}
	format := r.objectFormat(ctx)
	var out []change
	var files []string
	nUntracked := 0
	add := func(p string, isUntracked bool) error {
		if strings.HasSuffix(p, "/") { // a nested repository: a gitlink, not content
			return nil
		}
		if hasControl(p, false) {
			return fmt.Errorf("review: path %q holds control characters", p)
		}
		if isUntracked {
			nUntracked++
		}
		full := filepath.Join(r.top, filepath.FromSlash(p))
		fi, err := os.Lstat(full)
		switch {
		case errors.Is(err, os.ErrNotExist):
			out = append(out, change{path: p})
		case err != nil:
			return err
		case fi.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(full)
			if err != nil {
				return err
			}
			out = append(out, change{p, blobID(format, []byte(target))})
		case fi.IsDir():
		default:
			files = append(files, p)
		}
		return nil
	}
	for _, p := range splitZ(tracked) {
		if err := add(p, false); err != nil {
			return nil, 0, err
		}
	}
	for _, p := range splitZ(untracked) {
		if err := add(p, true); err != nil {
			return nil, 0, err
		}
	}
	if len(files) > 0 {
		in := &repo{top: r.top, safe: r.safe, stdin: strings.NewReader(strings.Join(files, "\n") + "\n")}
		ids, err := in.git(ctx, nil, "hash-object", "--stdin-paths")
		if err != nil {
			return nil, 0, err
		}
		lines := strings.Fields(string(ids))
		if len(lines) != len(files) {
			return nil, 0, fmt.Errorf("review: hash-object gave %d ids for %d files", len(lines), len(files))
		}
		for i, p := range files {
			out = append(out, change{p, lines[i]})
		}
	}
	return out, nUntracked, nil
}

// treeChanges is every path of tree that differs from base, with its blob id
// ("" if deleted); gitlinks are left out, as worktreeChanges leaves them.
func (r *repo) treeChanges(ctx context.Context, base Base, tree string) ([]change, error) {
	raw, err := r.git(ctx, nil, "diff-tree", "-r", "-z", "--no-renames", "--raw", base.SHA, tree)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(string(raw), "\x00")
	var out []change
	for i := 0; i+1 < len(parts); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(parts[i], ":"))
		if len(meta) < 5 {
			break
		}
		newMode, newSHA, status := meta[1], meta[3], meta[4]
		if newMode == "160000" || meta[0] == "160000" {
			continue
		}
		c := change{path: parts[i+1]}
		if !strings.HasPrefix(status, "D") {
			c.blob = newSHA
		}
		out = append(out, c)
	}
	return out, nil
}

// computePlanToken binds the plan: the content of every changed path and where it
// goes.
func computePlanToken(cs []change, pushURL, branch, prBase, repo, head, baseSHA string) string {
	sorted := append([]change(nil), cs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].path < sorted[j].path })
	h := sha256.New()
	fmt.Fprintf(h, "plan\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00", pushURL, branch, prBase, repo, head, baseSHA)
	for _, c := range sorted {
		fmt.Fprintf(h, "%s\x00%s\n", c.path, c.blob)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// displayURL drops credentials from a URL for display.
func displayURL(raw string) (string, string) {
	if u, err := url.Parse(raw); err == nil && u.Scheme != "" && u.Host != "" {
		u.User = nil
		return u.String(), u.Hostname()
	}
	if c := strings.IndexByte(raw, ':'); c > 0 && !strings.Contains(raw[:c], "/") {
		host := raw[:c]
		if at := strings.LastIndexByte(host, '@'); at >= 0 {
			host = host[at+1:]
		}
		return raw, host
	}
	return raw, ""
}

// planned is a plan with what approve needs to act on it.
type planned struct {
	ApprovePlan
	r       *repo
	rawURL  string
	changes []change
	api     string
	token   string
	owner   string
	name    string
	current string // the checked-out branch, "" when detached
}

// plan resolves and checks everything approve needs, read-only.
func plan(ctx context.Context, dir string, base Base, opt ApproveOptions) (*planned, error) {
	if oneLine(opt.Title) == "" {
		return nil, errors.New("review: a pull request needs a title")
	}
	r, err := open(ctx, dir)
	if err != nil {
		return nil, err
	}
	p := &planned{r: r}
	if out, err := r.git(ctx, []int{1}, "symbolic-ref", "-q", "--short", "HEAD"); err == nil {
		p.current = strings.TrimSpace(string(out))
	}
	branch := strings.TrimSpace(opt.Branch)
	if branch == "" {
		if p.current == "" {
			return nil, errors.New("review: HEAD is detached: name the branch to push")
		}
		branch = p.current
	}
	remotes := map[string]bool{}
	if out, err := r.git(ctx, nil, "remote"); err == nil {
		for _, n := range strings.Fields(string(out)) {
			remotes[n] = true
		}
	}
	want := strings.TrimSpace(opt.Base)
	par := opt.Parent
	if par != nil {
		// STACKED-PR: the parent's branch is the PR base.
		pb := strings.TrimSpace(par.Branch)
		switch {
		case par.PR <= 0:
			return nil, errors.New("review: the parent review has no pull request to stack on")
		case !validBranchName(pb):
			return nil, fmt.Errorf("review: bad parent review branch %q", Printable(pb))
		case want != "" && want != pb:
			return nil, fmt.Errorf("review: the PR base %q disagrees with the parent review's branch %q; name one of them", want, pb)
		}
		want = pb
	}
	remote, prBase := "origin", want
	if i := strings.IndexByte(base.Ref, '/'); i > 0 && remotes[base.Ref[:i]] {
		remote = base.Ref[:i]
		if prBase == "" {
			prBase = base.Ref[i+1:]
		}
	} else if prBase == "" {
		if base.Source == "head" || base.Ref == "" || base.Ref == "HEAD" {
			return nil, errors.New("review: no PR base: name the branch to merge into")
		}
		prBase = base.Ref
	}
	switch {
	case !remotes[remote]:
		return nil, fmt.Errorf("review: no remote %q to push to", remote)
	case !validRef(branch) || !validRef(prBase) || strings.ContainsAny(branch, ":+^~"):
		return nil, fmt.Errorf("review: bad branch %q or base %q", branch, prBase)
	case branch == prBase:
		return nil, fmt.Errorf("review: the branch to push is the PR base (%s): push the agent's own branch", branch)
	}
	keys, err := r.steeringConfig(ctx)
	if err != nil {
		return nil, err
	}
	if len(keys) > 0 {
		return nil, fmt.Errorf("review: the repository's own git config sets %s, which can redirect a push or run a program during it; approve does not push through it (remove them, or push yourself)", strings.Join(keys, ", "))
	}
	if p.api, err = APIBase(); err != nil {
		return nil, err
	}
	if p.token, _, err = GitHubToken(); err != nil {
		return nil, err
	}
	out, err := r.git(ctx, nil, "remote", "get-url", remote)
	if err != nil {
		return nil, err
	}
	p.rawURL = strings.TrimSpace(string(out))
	if p.owner, p.name, err = PRTarget(p.rawURL, p.api); err != nil {
		return nil, err
	}
	if par != nil {
		// A stack never crosses repositories (GitHub names compare without case).
		if !strings.EqualFold(strings.TrimSpace(par.Repo), p.owner+"/"+p.name) {
			return nil, fmt.Errorf("review: the parent review is on another repository (%s), not %s/%s", Printable(par.Repo), p.owner, p.name)
		}
		p.ParentPR = par.PR
	}
	head, err := r.git(ctx, nil, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	if p.changes, p.Untracked, err = r.worktreeChanges(ctx, base); err != nil {
		return nil, err
	}
	if len(p.changes) > DefaultLimits.MaxFiles {
		return nil, fmt.Errorf("review: too many changed files (%d) to approve in one review; the cap is %d", len(p.changes), DefaultLimits.MaxFiles)
	}
	var secrets []string
	for _, c := range p.changes {
		if c.blob != "" && secretPath(c.path) {
			secrets = append(secrets, c.path)
		}
	}
	if len(secrets) > 0 {
		return nil, fmt.Errorf("review: approve does not commit secret-looking files: %s (gitignore them, or commit them yourself)", strings.Join(secrets, ", "))
	}
	p.PushURL, p.Host = displayURL(p.rawURL)
	p.Repo, p.Remote, p.Branch, p.Base, p.Head = p.owner+"/"+p.name, remote, branch, prBase, strings.TrimSpace(string(head))
	p.Files = len(p.changes)
	p.ApprovePlan.Token = computePlanToken(p.changes, p.rawURL, branch, prBase, p.Repo, p.Head, base.SHA)
	return p, nil
}

// PlanApprove is approve's plan, computed read-only: where the commit goes,
// what it holds, and the plan_token approve must be given.
func PlanApprove(ctx context.Context, dir string, base Base, opt ApproveOptions) (ApprovePlan, error) {
	p, err := plan(ctx, dir, base, opt)
	if err != nil {
		return ApprovePlan{}, err
	}
	return p.ApprovePlan, nil
}

// validBranchName keeps the parent review's branch to what git accepts as a
// branch name (git check-ref-format --branch): no "..", "@{", ".lock" end,
// control or special characters, and no empty, dot-led or dot-ended part.
func validBranchName(b string) bool {
	if !validRef(b) || b == "@" || strings.Contains(b, "..") || strings.Contains(b, "@{") ||
		strings.HasSuffix(b, ".lock") || strings.HasSuffix(b, ".") || strings.ContainsAny(b, ":?*[\\^~") {
		return false
	}
	for _, c := range b {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	for _, part := range strings.Split(b, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}
