// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Design 139 part b (security-lead-rysh-code row 15851 N-5): a reviewer's
// conversation holds what a stranger's pull request said to it, so it comes
// back only through its own gated line (reviewPRResumeLine), never through a
// plain resume. A pane is a reviewer when it carries the review.pr mark, or
// when its claude session id is one `##review pr` recorded as a launch: a
// crafted snapshot or ##pane meta can drop the mark, not the record. Every
// lookup fails closed.

// errReviewPRBadRecord is a launch record that names no valid session: it
// cannot be any reviewer's, so the scan skips it (row 15887 LOW-2).
var errReviewPRBadRecord = errors.New("holds no valid session id")

// reviewPRLaunchFile is a launch record's name in the state dir.
var reviewPRLaunchFile = regexp.MustCompile(`^pr-([1-9][0-9]{0,8})-([0-9a-f]{40}(?:[0-9a-f]{24})?)\.session$`)

// reviewPRParseMark reads a review.pr mark, "<n>@<full head sha>".
func reviewPRParseMark(v string) (int, string, bool) {
	ns, head, ok := strings.Cut(v, "@")
	if !ok {
		return 0, "", false
	}
	n, err := strconv.Atoi(ns)
	if err != nil || n <= 0 || strconv.Itoa(n) != ns || !reviewPRSHA.MatchString(head) {
		return 0, "", false
	}
	return n, head, true
}

// reviewPRReadLaunch is the recorded launch session of (n, head), read only
// from a regular file; it creates nothing.
func reviewPRReadLaunch(stateDir string, n int, head string) (string, error) {
	p := filepath.Join(stateDir, fmt.Sprintf("pr-%d-%s.session", n, head))
	if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("no reviewer of pull request #%d at %.12s was launched", n, head)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("the reviewer record of pull request #%d cannot be read", n)
	}
	sid := strings.TrimSpace(string(b))
	if !validAgentSessionID(sid) {
		return "", fmt.Errorf("the reviewer record of pull request #%d %w", n, errReviewPRBadRecord)
	}
	return sid, nil
}

// reviewPRFindLaunch is the (n, head) whose recorded launch session is sid.
// A state dir that does not exist records nothing; one that cannot be read
// is an error.
func reviewPRFindLaunch(stateDir, sid string) (int, string, bool, error) {
	es, err := os.ReadDir(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, errors.New("the reviewer records cannot be read")
	}
	for _, e := range es {
		m := reviewPRLaunchFile.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		got, err := reviewPRReadLaunch(stateDir, n, m[2])
		if errors.Is(err, errReviewPRBadRecord) {
			continue
		}
		if err != nil {
			return 0, "", false, err
		}
		if got == sid {
			return n, m[2], true, nil
		}
	}
	return 0, "", false, nil
}

// reviewPRPaneRefusal is why p, whose agent's session id is sid, must not be
// resumed or restarted by a plain line: it is a reviewer. "" when it is not.
// stateDir "" checks the mark only.
func reviewPRPaneRefusal(p ansaPane, sid, stateDir string) string {
	return reviewPRRefusal(p.ID, p.meta, sid, stateDir)
}

// reviewPRRefusal is reviewPRPaneRefusal for pane id with meta.
func reviewPRRefusal(id string, meta func(string) string, sid, stateDir string) string {
	if mark := strings.TrimSpace(meta(reviewMetaPR)); mark != "" {
		return fmt.Sprintf("pane %s reviews a pull request (%s): it comes back only through its own gated line", id, mark)
	}
	if stateDir == "" || sid == "" {
		return ""
	}
	n, _, found, err := reviewPRFindLaunch(stateDir, sid)
	switch {
	case err != nil:
		return fmt.Sprintf("pane %s: %v, so rysh cannot tell whether it reviews a pull request", id, err)
	case found:
		return fmt.Sprintf("pane %s runs the reviewer of pull request #%d: it comes back only through its own gated line", id, n)
	}
	return ""
}

// reviewPRResumeLine is the restart sweep's line for a reviewer pane, and
// whether p is one. A reviewer comes back as it was launched (plan-first,
// reads held to its worktree, user settings only, no MCP servers,
// exec-clean), in that worktree whatever its meta says, or not at all.
func reviewPRResumeLine(p ansaPane, kind, sid string, sessionExists func(string) bool, pol nativeSandboxPolicy) (string, bool) {
	stateDir := ""
	if pol.RyshDir != "" {
		stateDir = reviewPRStateDir(pol.RyshDir)
	}
	var n int
	var head string
	if mark := strings.TrimSpace(p.meta(reviewMetaPR)); mark != "" {
		var ok bool
		if n, head, ok = reviewPRParseMark(mark); !ok {
			return nativeAgentNotStarted("this pane's pull request reviewer mark is not well formed"), true
		}
		if stateDir == "" {
			return nativeAgentNotStarted("no rysh dir to find this pull request reviewer's record in"), true
		}
		rec, err := reviewPRReadLaunch(stateDir, n, head)
		if err != nil {
			return nativeAgentNotStarted(err.Error()), true
		}
		sid = rec
	} else {
		if stateDir == "" || sid == "" {
			return "", false
		}
		var found bool
		var err error
		if n, head, found, err = reviewPRFindLaunch(stateDir, sid); err != nil {
			return nativeAgentNotStarted(err.Error() + ", so this pane may hold a pull request reviewer"), true
		} else if !found {
			return "", false
		}
	}
	switch {
	case nativeAgentKind(kind) != nativeAgentClaude:
		return nativeAgentNotStarted("only claude reviews a pull request"), true
	case pol.Err != nil:
		return nativeAgentNotStarted("cannot read this workspace's sandbox settings: " + pol.Err.Error()), true
	case pol.Settings.Required:
		return nativeAgentNotStarted("this workspace requires a sandbox, and a pull request reviewer cannot carry one"), true
	case !sessionExists(sid):
		return nativeAgentNotStarted(fmt.Sprintf("the conversation of the reviewer of pull request #%d is gone", n)), true
	}
	root, err := filepath.Abs(filepath.Join(pol.RyshDir, "review-prs"))
	if err != nil {
		return nativeAgentNotStarted("the pull request worktrees cannot be placed"), true
	}
	wt := filepath.Join(root, fmt.Sprintf("pr-%d-%s", n, head[:12]))
	if fi, err := os.Lstat(wt); err != nil || !fi.IsDir() {
		return nativeAgentNotStarted(fmt.Sprintf("the worktree of pull request #%d at %.12s is gone", n, head)), true
	}
	args, why := reviewPRAgentArgs(nativeAgentClaude, "", "")
	if why != "" {
		return nativeAgentNotStarted(why), true
	}
	return reviewPRClaudeLine(nativeAgentClaude, "--resume", sid, args, wt), true
}

// resumeLine is ansaResumeLine for a pane this router may hold a reviewer
// in: a reviewer is refused, marked or not.
func (r *ansaRouter) resumeLine(p ansaPane, agent, sid string) (string, error) {
	if why := reviewPRPaneRefusal(p, sid, r.reviewState); why != "" {
		return "", errors.New(why)
	}
	return ansaResumeLine(p, agent, sid)
}
