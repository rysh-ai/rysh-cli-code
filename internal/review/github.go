// SPDX-License-Identifier: Apache-2.0

package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// SC-C2 (G3 part 2): read a pull request's state and checks, and merge it.
// Same rules as OpenPR: the token is read by name and sent only as the
// Authorization header to the configured API, a redirect is not followed, a
// reply body is capped and never echoed (only GitHub's one-line message),
// and a link is shown only when it is https on the API's own host.

// Merge errors carry the reply codes the panel switches on.
var (
	ErrNoPR       = errors.New("no_pr")
	ErrNoToken    = errors.New("no_token")
	ErrGitHub     = errors.New("github_error")
	ErrGateClosed = errors.New("gate_closed")
)

// MaxChecks bounds the checks read for one commit; more is checks_unknown.
const MaxChecks = 300

// GitHub is one repository on the API, with the token to read and merge it.
type GitHub struct {
	API, Owner, Name string
	token            string
}

// NewGitHub resolves the API and the token by name. No token is ErrNoToken.
func NewGitHub(owner, name string) (*GitHub, error) {
	api, err := APIBase()
	if err != nil {
		return nil, err
	}
	tok, _, err := GitHubToken()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoToken, err)
	}
	return &GitHub{API: api, Owner: owner, Name: name, token: tok}, nil
}

// Repo is owner/name.
func (g *GitHub) Repo() string { return g.Owner + "/" + g.Name }

// githubError is a refused call: the status and GitHub's one-line message.
type githubError struct {
	Status int
	Msg    string
}

func (e *githubError) Error() string {
	return fmt.Sprintf("review: GitHub %d: %s", e.Status, e.Msg)
}

func (e *githubError) Unwrap() error { return ErrGitHub }

// do sends one request to path (below /repos/{owner}/{name}) and decodes a
// 2xx reply into out.
func (g *GitHub) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	endpoint := g.API + "/repos/" + url.PathEscape(g.Owner) + "/" + url.PathEscape(g.Name) + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "rysh-review")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: apiTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrGitHub, g.Repo(), errors.Unwrap(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := oneLine(e.Message)
		if len(msg) > 200 {
			msg = msg[:200]
		}
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return &githubError{resp.StatusCode, msg}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%w: %s: unreadable reply", ErrGitHub, g.Repo())
	}
	return nil
}

// link is u when it is https on the API's own site, else "".
func (g *GitHub) link(u string) string {
	want := "github.com"
	if g.API != defaultGitHubAPI {
		if a, err := url.Parse(g.API); err == nil {
			want = a.Hostname()
		}
	}
	if p, err := url.Parse(u); err == nil && p.Scheme == "https" && strings.EqualFold(p.Hostname(), want) && p.User == nil {
		return u
	}
	return ""
}

// PRInfo is a pull request as the panel shows it.
type PRInfo struct {
	Number    int    `json:"number"`
	HTMLURL   string `json:"html_url,omitempty"`
	State     string `json:"state"` // open | closed | merged
	Draft     bool   `json:"draft"`
	Base      string `json:"base"`
	BaseSHA   string `json:"-"`
	HeadSHA   string `json:"head_sha"`
	Mergeable string `json:"mergeable"` // clean | conflict | blocked | unknown
	BehindBy  int    `json:"behind_by"`
	// BehindKnown is false when the compare read failed.
	BehindKnown bool `json:"-"`
}

type ghPR struct {
	Number         int    `json:"number"`
	HTMLURL        string `json:"html_url"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	MergedAt       string `json:"merged_at"`
	Draft          bool   `json:"draft"`
	Mergeable      *bool  `json:"mergeable"`
	MergeableState string `json:"mergeable_state"`
	Head           struct {
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"base"`
}

// mergeableOf maps GitHub's mergeable_state to the panel's four words.
func mergeableOf(state string, mergeable *bool) string {
	switch state {
	case "clean", "unstable", "has_hooks":
		if mergeable != nil && *mergeable {
			return "clean"
		}
	case "dirty":
		return "conflict"
	case "blocked", "behind":
		return "blocked"
	}
	return "unknown"
}

func (g *GitHub) info(p ghPR) PRInfo {
	state := p.State
	if p.Merged || p.MergedAt != "" {
		state = "merged"
	}
	return PRInfo{
		Number: p.Number, HTMLURL: g.link(p.HTMLURL), State: state, Draft: p.Draft,
		Base: p.Base.Ref, BaseSHA: p.Base.SHA, HeadSHA: p.Head.SHA,
		Mergeable: mergeableOf(p.MergeableState, p.Mergeable),
	}
}

var shaRe = func(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// PR reads pull request n, and how far its head is behind its base.
func (g *GitHub) PR(ctx context.Context, n int) (PRInfo, error) {
	var p ghPR
	if err := g.do(ctx, http.MethodGet, "/pulls/"+strconv.Itoa(n), nil, nil, &p); err != nil {
		var ge *githubError
		if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
			return PRInfo{}, fmt.Errorf("%w: %s#%d", ErrNoPR, g.Repo(), n)
		}
		return PRInfo{}, err
	}
	if p.Number != n || !shaRe(p.Head.SHA) {
		return PRInfo{}, fmt.Errorf("%w: %s#%d: unreadable pull request", ErrGitHub, g.Repo(), n)
	}
	info := g.info(p)
	if shaRe(p.Base.SHA) {
		var c struct {
			BehindBy *int `json:"behind_by"`
		}
		if g.do(ctx, http.MethodGet, "/compare/"+p.Base.SHA+"..."+p.Head.SHA, nil, nil, &c) == nil && c.BehindBy != nil {
			info.BehindBy, info.BehindKnown = *c.BehindBy, true
		}
	}
	return info, nil
}

// FindPR is the newest pull request whose head is owner:branch (any state);
// 0 when there is none.
func (g *GitHub) FindPR(ctx context.Context, branch string) (int, error) {
	var ps []ghPR
	q := url.Values{"head": {g.Owner + ":" + branch}, "state": {"all"}, "sort": {"created"}, "direction": {"desc"}, "per_page": {"1"}}
	if err := g.do(ctx, http.MethodGet, "/pulls", q, nil, &ps); err != nil {
		return 0, err
	}
	if len(ps) == 0 {
		return 0, nil
	}
	return ps[0].Number, nil
}

// Check is one check run or commit status on the head.
type Check struct {
	// ID is the check run's id (CI-LOOP's ci_send names it); 0 for a legacy
	// commit status, which has no job log.
	ID         int64  `json:"id,omitempty"`
	Name       string `json:"name"`
	State      string `json:"state"` // queued | running | success | failure | cancelled | skipped | neutral
	HTMLURL    string `json:"html_url,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
}

// ChecksSummary counts the checks.
type ChecksSummary struct {
	Total   int `json:"total"`
	Pass    int `json:"pass"`
	Fail    int `json:"fail"`
	Pending int `json:"pending"`
}

// Checks are the head's checks; Capped is true when there were more than
// MaxChecks (the list is then not the whole truth).
type Checks struct {
	List    []Check       `json:"checks"`
	Summary ChecksSummary `json:"checks_summary"`
	Capped  bool          `json:"-"`
}

// checkRunState maps a check run's status and conclusion to the panel's word.
func checkRunState(status, conclusion string) string {
	switch status {
	case "queued", "requested", "waiting", "pending":
		return "queued"
	case "in_progress":
		return "running"
	case "completed":
	default:
		return "queued" // an unknown status is not a pass
	}
	switch conclusion {
	case "success":
		return "success"
	case "skipped":
		return "skipped"
	case "neutral":
		return "neutral"
	case "cancelled":
		return "cancelled"
	}
	return "failure" // failure, timed_out, action_required, stale, startup_failure, unknown
}

// statusState maps a legacy commit status.
func statusState(s string) string {
	switch s {
	case "success":
		return "success"
	case "pending":
		return "running"
	}
	return "failure" // error, failure, unknown
}

// Checks reads every check run and legacy commit status on sha.
func (g *GitHub) Checks(ctx context.Context, sha string) (Checks, error) {
	if !shaRe(sha) {
		return Checks{}, fmt.Errorf("%w: bad sha", ErrGitHub)
	}
	var out Checks
	for page := 1; ; page++ {
		var r struct {
			Total int `json:"total_count"`
			Runs  []struct {
				ID          int64  `json:"id"`
				Name        string `json:"name"`
				Status      string `json:"status"`
				Conclusion  string `json:"conclusion"`
				HTMLURL     string `json:"html_url"`
				CompletedAt string `json:"completed_at"`
			} `json:"check_runs"`
		}
		q := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		if err := g.do(ctx, http.MethodGet, "/commits/"+sha+"/check-runs", q, nil, &r); err != nil {
			return Checks{}, err
		}
		for _, c := range r.Runs {
			out.List = append(out.List, Check{ID: c.ID, Name: oneLine(c.Name), State: checkRunState(c.Status, c.Conclusion), HTMLURL: g.link(c.HTMLURL), FinishedAt: c.CompletedAt})
		}
		if len(out.List) >= MaxChecks {
			out.Capped = true
			break
		}
		if len(r.Runs) == 0 || len(out.List) >= r.Total {
			break
		}
	}
	var st struct {
		Statuses []struct {
			Context   string `json:"context"`
			State     string `json:"state"`
			TargetURL string `json:"target_url"`
			UpdatedAt string `json:"updated_at"`
		} `json:"statuses"`
		Total int `json:"total_count"`
	}
	if err := g.do(ctx, http.MethodGet, "/commits/"+sha+"/status", url.Values{"per_page": {"100"}}, nil, &st); err != nil {
		return Checks{}, err
	}
	if st.Total > len(st.Statuses) {
		out.Capped = true
	}
	for _, s := range st.Statuses {
		c := Check{Name: oneLine(s.Context), State: statusState(s.State), HTMLURL: g.link(s.TargetURL)}
		if c.State != "running" {
			c.FinishedAt = s.UpdatedAt
		}
		out.List = append(out.List, c)
	}
	sort.SliceStable(out.List, func(i, j int) bool { return out.List[i].Name < out.List[j].Name })
	for _, c := range out.List {
		out.Summary.Total++
		switch c.State {
		case "success", "skipped", "neutral":
			out.Summary.Pass++
		case "queued", "running":
			out.Summary.Pending++
		default:
			out.Summary.Fail++
		}
	}
	return out, nil
}

// Merge merges pull request n with method, only if its head is still sha
// (GitHub answers 409 otherwise). It returns the merge commit's sha.
func (g *GitHub) Merge(ctx context.Context, n int, sha, method string) (string, error) {
	if !shaRe(sha) || !mergeMethods[method] {
		return "", fmt.Errorf("%w: bad merge request", ErrGitHub)
	}
	var r struct {
		SHA    string `json:"sha"`
		Merged bool   `json:"merged"`
	}
	body := map[string]string{"sha": sha, "merge_method": method}
	if err := g.do(ctx, http.MethodPut, "/pulls/"+strconv.Itoa(n)+"/merge", nil, body, &r); err != nil {
		return "", err
	}
	if !r.Merged {
		return "", fmt.Errorf("%w: %s#%d: GitHub did not merge", ErrGitHub, g.Repo(), n)
	}
	return r.SHA, nil
}

// RetargetResult is one stacked PR's re-target after its parent merged.
type RetargetResult struct {
	Child   int    `json:"child"`
	From    string `json:"from"`
	To      string `json:"to"`
	Changed bool   `json:"changed"`
}

// RetargetChild (STACKED-PR) moves pull request child from its parent's
// branch to the parent's own base once the parent PR is merged: one PATCH
// that names only the base. A parent not merged, a child not open, or a
// child whose base is no longer parentBranch is refused and nothing is
// written; a child already on the parent's base (GitHub moves it when the
// parent's branch is deleted) is left as it is.
func (g *GitHub) RetargetChild(ctx context.Context, child, parent int, parentBranch string) (RetargetResult, error) {
	pi, err := g.PR(ctx, parent)
	if err != nil {
		return RetargetResult{}, err
	}
	if pi.State != "merged" {
		return RetargetResult{}, fmt.Errorf("review: parent PR #%d is not merged (%s); PR #%d left on it", parent, pi.State, child)
	}
	ci, err := g.PR(ctx, child)
	if err != nil {
		return RetargetResult{}, err
	}
	r := RetargetResult{Child: child, From: ci.Base, To: pi.Base}
	switch {
	case ci.State != "open":
		return r, fmt.Errorf("review: PR #%d is not open (%s)", child, ci.State)
	case ci.Base == pi.Base:
		return r, nil
	case ci.Base != parentBranch:
		return r, fmt.Errorf("review: PR #%d targets %s, not the parent's branch %s; left as is", child, Printable(ci.Base), Printable(parentBranch))
	case !validRef(pi.Base):
		return r, fmt.Errorf("%w: parent PR #%d has an unusable base", ErrGitHub, parent)
	}
	var p ghPR
	if err := g.do(ctx, http.MethodPatch, "/pulls/"+strconv.Itoa(child), nil, map[string]string{"base": pi.Base}, &p); err != nil {
		return r, err
	}
	if p.Base.Ref != pi.Base {
		return r, fmt.Errorf("%w: %s#%d: GitHub did not move the base", ErrGitHub, g.Repo(), child)
	}
	r.Changed = true
	return r, nil
}

// mergeMethods are GitHub's three.
var mergeMethods = map[string]bool{"merge": true, "squash": true, "rebase": true}
