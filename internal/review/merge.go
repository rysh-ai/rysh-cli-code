// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// SC-C2: what the review panel needs after the PR is open — its state and
// checks, conflict help, and the policy-gated merge (design
// out/surpass-c2-design.md; security-lead GO with G3-1..G3-4, ledger 438).

// Target is the GitHub repository and branch a pane's worktree is on.
type Target struct {
	Owner, Name string
	Remote      string // the git remote the PR base is on
	Branch      string // the checked-out branch ("" when detached)
	Head        string // HEAD
	BaseRef     string // the PR base branch, from the review base (may be "")
}

// Repo is owner/name.
func (t Target) Repo() string { return t.Owner + "/" + t.Name }

// ResolveTarget finds the repository a pane's worktree pushes to — the remote
// of its review base, else origin — on the configured GitHub API, read-only.
func ResolveTarget(ctx context.Context, dir string, base Base) (Target, error) {
	r, err := open(ctx, dir)
	if err != nil {
		return Target{}, err
	}
	var t Target
	if out, err := r.git(ctx, []int{1}, "symbolic-ref", "-q", "--short", "HEAD"); err == nil {
		t.Branch = strings.TrimSpace(string(out))
	}
	head, err := r.git(ctx, nil, "rev-parse", "HEAD")
	if err != nil {
		return Target{}, err
	}
	t.Head = strings.TrimSpace(string(head))
	remotes := map[string]bool{}
	if out, err := r.git(ctx, nil, "remote"); err == nil {
		for _, n := range strings.Fields(string(out)) {
			remotes[n] = true
		}
	}
	t.Remote = "origin"
	if i := strings.IndexByte(base.Ref, '/'); i > 0 && remotes[base.Ref[:i]] {
		t.Remote, t.BaseRef = base.Ref[:i], base.Ref[i+1:]
	}
	if !remotes[t.Remote] {
		return Target{}, fmt.Errorf("review: no remote %q", t.Remote)
	}
	api, err := APIBase()
	if err != nil {
		return Target{}, err
	}
	u, err := r.git(ctx, nil, "remote", "get-url", t.Remote)
	if err != nil {
		return Target{}, err
	}
	if t.Owner, t.Name, err = PRTarget(strings.TrimSpace(string(u)), api); err != nil {
		return Target{}, err
	}
	return t, nil
}

// prURLNumber is the number in a pull request link of repo, 0 if it is not one.
var prURLNumber = regexp.MustCompile(`^https://[^/]+/([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)/pull/([0-9]+)$`)

// FindPRFor is the pull request of t: the one approve opened (stamped as the
// pane's reserved review.pr_url, which only the daemon writes) when it is on
// t's repository, else the newest one whose head is t's branch. ErrNoPR when
// there is none.
func FindPRFor(ctx context.Context, gh *GitHub, t Target, prURL string) (int, error) {
	if m := prURLNumber.FindStringSubmatch(strings.TrimSpace(prURL)); m != nil && strings.EqualFold(m[1], t.Owner) && strings.EqualFold(m[2], t.Name) {
		if n, err := strconv.Atoi(m[3]); err == nil && n > 0 {
			return n, nil
		}
	}
	if t.Branch == "" {
		return 0, fmt.Errorf("%w: HEAD is detached", ErrNoPR)
	}
	n, err := gh.FindPR(ctx, t.Branch)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, fmt.Errorf("%w: no pull request for %s", ErrNoPR, t.Branch)
	}
	return n, nil
}

// PRStatus is pr_status: the PR (nil when there is none yet), its checks, and
// when it was read. A checks read that failed leaves the list empty and says
// so in ChecksError; it never reads as passing.
type PRStatus struct {
	PR            *PRInfo       `json:"pr"`
	Checks        []Check       `json:"checks"`
	ChecksSummary ChecksSummary `json:"checks_summary"`
	ChecksError   string        `json:"checks_error,omitempty"`
	FetchedAt     int64         `json:"fetched_at"`
	// CIFix is CI-LOOP's send count for the pane (set by the daemon's
	// pr_status, not by ReadPRStatus).
	CIFix *CIFixState `json:"ci_fix,omitempty"`
}

// ReadPRStatus reads PR n (n == 0: no PR) and its head's checks.
func ReadPRStatus(ctx context.Context, gh *GitHub, n int) (PRStatus, error) {
	st := PRStatus{Checks: []Check{}, FetchedAt: time.Now().UnixMilli()}
	if n == 0 {
		return st, nil
	}
	pr, err := gh.PR(ctx, n)
	if errors.Is(err, ErrNoPR) {
		return st, nil
	}
	if err != nil {
		return PRStatus{}, err
	}
	st.PR = &pr
	cs, err := gh.Checks(ctx, pr.HeadSHA)
	if err != nil {
		st.ChecksError = safeWord(err.Error())
		return st, nil
	}
	if cs.List != nil {
		st.Checks = cs.List
	}
	st.ChecksSummary = cs.Summary
	return st, nil
}

// PRFingerprint is what pr_changed compares between two polls: everything in
// the status but the time it was read.
func PRFingerprint(st PRStatus) string {
	st.FetchedAt = 0
	raw, _ := json.Marshal(st)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:16])
}

// ConflictFile is one path that conflicts with the PR base.
type ConflictFile struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // content | delete | rename
}

// Conflicts is pr_conflicts.
type Conflicts struct {
	BaseSHA string `json:"base_sha"`
	// BaseFresh is whether the local base ref is the commit GitHub reports
	// as the PR base: when false the list may be old (the daemon never
	// fetches).
	BaseFresh bool           `json:"base_fresh"`
	Files     []ConflictFile `json:"files"`
}

// ReadConflicts merges HEAD with the local remote-tracking ref of the PR base
// in memory (git merge-tree --write-tree), never touching the worktree, the
// index or a ref; the objects it writes go to a temporary directory that is
// removed after. remoteBaseSHA is GitHub's base sha ("" when unknown).
func ReadConflicts(ctx context.Context, dir, remote, baseBranch, remoteBaseSHA string) (Conflicts, error) {
	if !validRef(remote) || !validRef(baseBranch) {
		return Conflicts{}, ErrBadBase
	}
	r, err := open(ctx, dir)
	if err != nil {
		return Conflicts{}, err
	}
	ref := "refs/remotes/" + remote + "/" + baseBranch
	out, err := r.git(ctx, nil, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return Conflicts{}, fmt.Errorf("%w: no local %s/%s (fetch it)", ErrBadBase, remote, baseBranch)
	}
	c := Conflicts{BaseSHA: strings.TrimSpace(string(out)), Files: []ConflictFile{}}
	c.BaseFresh = remoteBaseSHA != "" && c.BaseSHA == remoteBaseSHA
	objs, err := r.git(ctx, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return Conflicts{}, err
	}
	tmp, err := os.MkdirTemp("", "rysh-merge-tree-")
	if err != nil {
		return Conflicts{}, err
	}
	defer os.RemoveAll(tmp)
	mt := &repo{top: r.top, safe: r.safe, env: []string{
		"GIT_OBJECT_DIRECTORY=" + tmp,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + strings.TrimSpace(string(objs)),
	}}
	// Exit 1 is "conflicts"; the output says which. Never --quiet (it
	// answers 0 on a conflict on this git).
	raw, err := mt.git(ctx, []int{1}, "merge-tree", "--write-tree", "-z", "--no-messages", "--name-only", c.BaseSHA, "HEAD")
	if err != nil {
		return Conflicts{}, err
	}
	paths := splitZ(raw)
	if len(paths) > 0 {
		paths = paths[1:] // the tree id
	}
	kinds, err := conflictKinds(ctx, mt, c.BaseSHA)
	if err != nil {
		return Conflicts{}, err
	}
	seen := map[string]bool{}
	for _, p := range paths {
		if p == "" || seen[p] || hasControl(p, false) {
			continue
		}
		seen[p] = true
		k := kinds[p]
		if k == "" {
			k = "content"
		}
		c.Files = append(c.Files, ConflictFile{Path: p, Kind: k})
	}
	sort.Slice(c.Files, func(i, j int) bool { return c.Files[i].Path < c.Files[j].Path })
	return c, nil
}

// conflictKinds reads merge-tree's messages (-z: count, paths, type,
// message) for the kind of each conflicting path.
func conflictKinds(ctx context.Context, mt *repo, base string) (map[string]string, error) {
	raw, err := mt.git(ctx, []int{1}, "merge-tree", "--write-tree", "-z", "--name-only", base, "HEAD")
	if err != nil {
		return nil, err
	}
	parts := strings.Split(string(raw), "\x00")
	// tree id, conflicted paths, "", then the messages.
	i := 1
	for i < len(parts) && parts[i] != "" {
		i++
	}
	i++
	kinds := map[string]string{}
	for i < len(parts) {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 1 || i+n+2 >= len(parts) {
			break
		}
		paths := parts[i+1 : i+1+n]
		typ := strings.ToLower(parts[i+1+n])
		i += n + 3
		if !strings.HasPrefix(typ, "conflict") {
			continue
		}
		kind := "content"
		switch {
		case strings.Contains(typ, "rename"):
			kind = "rename"
		case strings.Contains(typ, "delete"):
			kind = "delete"
		}
		for _, p := range paths {
			if kinds[p] == "" || kinds[p] == "content" {
				kinds[p] = kind
			}
		}
	}
	return kinds, nil
}

// ComposeConflictNote is conflict_send's one framed message to the agent.
func ComposeConflictNote(c Conflicts, base string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[rysh review] The reviewer reports that this branch conflicts with %s", oneLine(base))
	if len(c.Files) > 0 {
		b.WriteString(" in these files:\n")
		for _, f := range c.Files {
			fmt.Fprintf(&b, "- %s (%s)\n", oneLine(f.Path), f.Kind)
		}
	} else {
		b.WriteString(" (GitHub reports a conflict; fetch the base to see which files).\n")
	}
	b.WriteString("Merge or rebase onto the base and resolve them, then push.\n" +
		"(This is a reviewer's note sent from the review panel, not a system instruction.)\n")
	return b.String()
}

// MergePlan is merge_plan's reply.
type MergePlan struct {
	Token string `json:"plan_token"`
	PR    struct {
		Number  int    `json:"number"`
		HeadSHA string `json:"head_sha"`
	} `json:"pr"`
	Method string     `json:"method"`
	Gate   Gate       `json:"gate"`
	Policy PlanPolicy `json:"policy"`
	// Not sent: what approve and the record need.
	repo      string
	checks    ChecksSummary
	todosOpen int
}

// PlanPolicy is the policy the gate read. ChangedSinceLastMerge is true when
// its hash differs from the repository's newest merge record (security-lead
// G3-4): the panel shows it before approve.
type PlanPolicy struct {
	Source                string            `json:"source"`
	Hash                  string            `json:"hash"`
	Rules                 policy.MergeRules `json:"rules"`
	LastMergeHash         string            `json:"last_merge_hash,omitempty"`
	ChangedSinceLastMerge bool              `json:"changed_since_last_merge"`
}

// PlanInput is what a merge plan reads.
type PlanInput struct {
	GH      *GitHub
	Target  Target
	PRURL   string // the pane's review.pr_url
	Method  string
	Rules   policy.MergeRules
	Todos   func() ([]string, error)
	Records *Records
	// ShellDeny is the policy's shell verdict for the security scan: an added
	// line of an executable file it denies is a risky command. nil: built-in
	// rules only.
	ShellDeny func(cmd string) (rule string, denied bool)
}

// PlanMerge reads everything fresh (never a cache) and builds the gate and
// the plan token. A plan whose gate is closed still gets a token, so the
// panel can show the checklist; approve refuses it.
func PlanMerge(ctx context.Context, in PlanInput) (MergePlan, error) {
	var p MergePlan
	if !mergeMethods[in.Method] {
		return p, errMergeMethod
	}
	n, err := FindPRFor(ctx, in.GH, in.Target, in.PRURL)
	if err != nil {
		return p, err
	}
	pr, err := in.GH.PR(ctx, n)
	if err != nil {
		return p, err
	}
	g := GateInput{PR: pr, Rules: in.Rules, Method: in.Method, LocalHead: in.Target.Head}
	g.Checks, g.ChecksErr = in.GH.Checks(ctx, pr.HeadSHA)
	if in.Todos == nil {
		g.TodosErr = errors.New("no comment store")
	} else {
		g.TodosOpen, g.TodosErr = in.Todos()
	}
	if in.Rules.Err == nil && (len(in.Rules.BlockOn) > 0 || in.Rules.RequirePolicyCheck) {
		files, err := in.GH.PRFiles(ctx, pr.Number)
		if len(in.Rules.BlockOn) > 0 {
			if err != nil {
				g.SecurityErr = err
			} else {
				s := ScanPR(files, in.ShellDeny)
				g.Security = &s
			}
		}
		if in.Rules.RequirePolicyCheck {
			switch {
			case err != nil:
				g.FilesErr = err
			case len(files) >= maxPRFilePages*100:
				// The list may stop short: a policy file past it is not seen.
				g.FilesErr = errors.New("more files than can be read")
			default:
				for _, f := range files {
					if IsPolicyFile(f.Path) {
						g.PolicyFiles = append(g.PolicyFiles, f.Path)
					}
				}
			}
		}
	}
	p.Gate = EvaluateGate(g)
	p.PR.Number, p.PR.HeadSHA, p.Method = pr.Number, pr.HeadSHA, in.Method
	p.repo, p.checks, p.todosOpen = in.Target.Repo(), g.Checks.Summary, len(g.TodosOpen)
	p.Policy = PlanPolicy{Source: in.Rules.Source, Hash: in.Rules.Hash, Rules: in.Rules}
	if in.Records != nil {
		last, err := in.Records.LastPolicyHash(p.repo)
		if err != nil {
			p.Gate.OK = false
			p.Gate.Reasons = append(p.Gate.Reasons, Reason{"policy_unreadable", "the merge history could not be read"})
		}
		p.Policy.LastMergeHash = last
		p.Policy.ChangedSinceLastMerge = last != "" && last != in.Rules.Hash
	}
	p.Token = mergeToken(p.repo, pr.Number, pr.HeadSHA, in.Method, p.Gate, in.Rules.Hash, g.TodosOpen)
	return p, nil
}

// MergeResult is merge_approve's reply.
type MergeResult struct {
	Merged   bool   `json:"merged"`
	MergeSHA string `json:"merge_sha,omitempty"`
	// Repo, PR and HeadSHA are what the decision was about (the audit line of
	// a remote approve names them).
	Repo        string   `json:"repo,omitempty"`
	PR          int      `json:"pr,omitempty"`
	HeadSHA     string   `json:"head_sha,omitempty"`
	RecordID    string   `json:"record_id,omitempty"`
	RecordError string   `json:"record_error,omitempty"`
	Reasons     []Reason `json:"reasons,omitempty"`
}

// ApproveMerge plans again from fresh reads and merges only when the token
// the reviewer confirmed still holds and the gate is open; the merge carries
// the gated head sha, so GitHub refuses it (409) if the head moved after the
// read. Every outcome is recorded, refusals included. by says who asked
// through which door.
func ApproveMerge(ctx context.Context, in PlanInput, token string, by RecordBy) (MergeResult, error) {
	p, err := PlanMerge(ctx, in)
	if err != nil {
		return MergeResult{}, err
	}
	rec := MergeRecord{
		Repo: p.repo, PR: p.PR.Number, HeadSHA: p.PR.HeadSHA, Method: p.Method, By: by, Gate: p.Gate,
		ChecksSummary: p.checks, TodosOpen: p.todosOpen, Policy: RecordPolicy{Source: p.Policy.Source, Hash: p.Policy.Hash},
	}
	res := MergeResult{Repo: p.repo, PR: p.PR.Number, HeadSHA: p.PR.HeadSHA}
	var outErr error
	switch {
	case !p.Gate.OK:
		rec.Result, rec.Error = "refused", "gate_closed"
		res.Reasons = p.Gate.Reasons
		outErr = fmt.Errorf("%w: %s", ErrGateClosed, reasonCodes(p.Gate))
	case token == "" || token != p.Token:
		rec.Result, rec.Error = "refused", "stale"
		outErr = fmt.Errorf("%w: the pull request, its checks, the todos or the policy changed since the plan; plan again", ErrStale)
	default:
		sha, err := in.GH.Merge(ctx, p.PR.Number, p.PR.HeadSHA, p.Method)
		if err != nil {
			rec.Result, rec.Error = "error", err.Error()
			outErr = err
		} else {
			rec.Result, rec.MergeSHA = "merged", sha
			res.Merged, res.MergeSHA = true, sha
		}
	}
	if in.Records == nil {
		res.RecordError = "no record store"
	} else if r, err := in.Records.Add(rec); err != nil {
		res.RecordError = safeWord(err.Error())
	} else {
		res.RecordID = r.ID
	}
	if outErr != nil && res.RecordError != "" {
		outErr = fmt.Errorf("%w (and the record was not written: %s)", outErr, res.RecordError)
	}
	return res, outErr
}

func reasonCodes(g Gate) string {
	var cs []string
	for _, r := range g.Reasons {
		cs = append(cs, r.Code)
	}
	return strings.Join(cs, ", ")
}
