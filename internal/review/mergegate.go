// SPDX-License-Identifier: Apache-2.0

package review

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// SC-C2 merge gate (design out/surpass-c2-design.md §6; security-lead GO,
// ledger 438). The gate FAILS CLOSED: every condition is a reason unless it
// was read and proven passing, and a read that failed is a reason, never a
// pass. Approve acts only on a plan whose gate is open and whose token still
// holds for fresh reads.

// Reason is one thing that holds the merge back; the panel shows them as a
// checklist.
type Reason struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// Gate is the merge decision.
type Gate struct {
	OK      bool     `json:"ok"`
	Reasons []Reason `json:"reasons"`
}

// GateInput is everything the gate reads. An *Err field set means that read
// failed.
type GateInput struct {
	PR        PRInfo
	Checks    Checks
	ChecksErr error
	// TodosOpen are the ids of blocking comments not resolved.
	TodosOpen []string
	TodosErr  error
	Rules     policy.MergeRules
	Method    string
	// LocalHead is the pane's HEAD: the commit the reviewer looked at.
	LocalHead    string
	LocalHeadErr error
	// Security is the SEC-REVIEW scan of the PR's diff; nil when it was not
	// run. SecurityErr is set when the diff could not be read.
	Security    *SecScan
	SecurityErr error
	// PolicyFiles are the pull request's files that are policy files, read
	// when merge.require_policy_check is on; FilesErr is set when the file
	// list could not be read.
	PolicyFiles []string
	FilesErr    error
}

// PolicyCheckName is the check a pull request that changes a policy file
// must pass under merge.require_policy_check (POLICY-CODE step 2).
const PolicyCheckName = "rysh/policy"

// IsPolicyFile reports whether path, in a pull request, is a policy file.
// Any file named policy.yaml counts (the project's .rysh/policy.yaml, an org
// policy repository's file): wider than rysh loads, never narrower.
func IsPolicyFile(p string) bool { return p != "" && path.Base(p) == policy.FileName }

// checkPassed reports whether the check named name read as success.
func checkPassed(in GateInput, name string) bool {
	if in.ChecksErr != nil {
		return false
	}
	for _, c := range in.Checks.List {
		if c.Name == name && c.State == "success" {
			return true
		}
	}
	return false
}

// EvaluateGate is the merge decision over in. Pure: no I/O.
func EvaluateGate(in GateInput) Gate {
	var rs []Reason
	add := func(code, text string) { rs = append(rs, Reason{code, text}) }
	r := in.Rules

	if r.Err != nil {
		add("policy_unreadable", "the policy failed to load; nothing merges until it is fixed (##policy)")
	} else {
		if r.Deny {
			add("policy_denied", "the policy denies merges from this session (merge.deny)")
		}
		allowed := false
		for _, m := range r.Methods {
			if m == in.Method {
				allowed = true
			}
		}
		if !allowed {
			add("policy_denied", "the policy does not allow the "+safeWord(in.Method)+" method (merge.methods: "+strings.Join(r.Methods, ", ")+")")
		}
	}

	switch in.PR.State {
	case "open":
	case "":
		add("pr_closed", "the pull request could not be read")
	default:
		add("pr_closed", "the pull request is "+safeWord(in.PR.State))
	}
	if in.PR.Draft {
		add("draft", "the pull request is a draft")
	}
	switch in.PR.Mergeable {
	case "clean":
	case "conflict":
		add("conflict", "the branch conflicts with "+safeWord(in.PR.Base))
	default: // blocked, unknown, ""
		add("github_blocked", "GitHub does not report the pull request as mergeable yet (branch protection, or still computing)")
	}

	switch {
	case in.LocalHeadErr != nil || in.LocalHead == "":
		add("head_moved", "the pane's HEAD could not be read")
	case in.LocalHead != in.PR.HeadSHA:
		add("head_moved", "the pull request's head is not the commit in the pane (push or refresh, then review again)")
	}

	if in.ChecksErr != nil {
		add("checks_unknown", "the checks could not be read")
	} else {
		s := in.Checks.Summary
		if s.Fail > 0 {
			add("checks_failing", strconv.Itoa(s.Fail)+" check(s) failing")
		}
		if s.Pending > 0 {
			add("checks_pending", strconv.Itoa(s.Pending)+" check(s) still running")
		}
		if in.Checks.Capped {
			add("checks_unknown", "more checks than can be read ("+strconv.Itoa(MaxChecks)+")")
		}
		if s.Total == 0 && (r.Err != nil || !r.AllowNoChecks) {
			add("checks_unknown", "no checks ran on this commit")
		}
		if r.Err == nil {
			passed := map[string]bool{}
			for _, c := range in.Checks.List {
				if c.State == "success" {
					passed[c.Name] = true
				}
			}
			var missing []string
			for _, name := range r.RequireChecks {
				if !passed[name] {
					missing = append(missing, safeWord(name))
				}
			}
			if len(missing) > 0 {
				add("checks_unknown", "required check(s) not passed: "+strings.Join(missing, ", "))
			}
		}
	}

	// POLICY-CODE step 2: a policy change merges only after rysh/policy
	// passed, and a file list that was not read cannot rule one out.
	if r.Err == nil && r.RequirePolicyCheck {
		switch {
		case in.FilesErr != nil:
			add("policy_unchecked", "the pull request's files could not be read, so a policy change cannot be ruled out (merge.require_policy_check)")
		case len(in.PolicyFiles) > 0 && !checkPassed(in, PolicyCheckName):
			add("policy_unchecked", "the pull request changes a policy file ("+safeWord(strings.Join(in.PolicyFiles, ", "))+") and the "+PolicyCheckName+" check has not passed (merge.require_policy_check)")
		}
	}

	switch {
	case in.TodosErr != nil:
		add("todos_open", "the review comments could not be read")
	case len(in.TodosOpen) > 0:
		add("todos_open", strconv.Itoa(len(in.TodosOpen))+" blocking todo(s) not resolved")
	}

	// SEC-REVIEW: a class merge.block_on names closes the gate on a finding,
	// and a scan that did not run or did not finish is never a pass.
	if r.Err == nil && len(r.BlockOn) > 0 {
		switch {
		case in.SecurityErr != nil || in.Security == nil:
			add("security_unknown", "the pull request's diff could not be scanned (merge.block_on)")
		case in.Security.Capped:
			add("security_unknown", "the security scan stopped at "+strconv.Itoa(MaxSecFindings)+" findings; not every line was scanned")
		default:
			for _, c := range r.BlockOn {
				if n := in.Security.Count(c); n > 0 {
					add("security_"+c, strconv.Itoa(n)+" "+strings.ReplaceAll(c, "_", " ")+" finding(s) in the diff (merge.block_on)")
				}
			}
		}
	}

	if r.Err == nil && r.RequireUpToDate {
		switch {
		case !in.PR.BehindKnown:
			add("behind_base", "how far the branch is behind "+safeWord(in.PR.Base)+" could not be read (merge.require_up_to_date)")
		case in.PR.BehindBy > 0:
			add("behind_base", "the branch is "+strconv.Itoa(in.PR.BehindBy)+" commit(s) behind "+safeWord(in.PR.Base)+" (merge.require_up_to_date)")
		}
	}

	if rs == nil {
		rs = []Reason{}
	}
	return Gate{OK: len(rs) == 0, Reasons: rs}
}

// safeWord is s on one line, at most 100 bytes, for a reason text.
func safeWord(s string) string {
	s = oneLine(s)
	if len(s) > 100 {
		s = s[:100]
	}
	return s
}

// mergeToken binds a merge plan to what the reviewer saw.
func mergeToken(repo string, pr int, head, method string, g Gate, policyHash string, todos []string) string {
	codes := make([]string, 0, len(g.Reasons))
	for _, r := range g.Reasons {
		codes = append(codes, r.Code)
	}
	sort.Strings(codes)
	ids := append([]string(nil), todos...)
	sort.Strings(ids)
	h := sha256.New()
	for _, part := range []string{"sc-c2-merge-v1", repo, strconv.Itoa(pr), head, method, strings.Join(codes, ","), policyHash, strings.Join(ids, ",")} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// errMergeMethod is a method that is not one of GitHub's three.
var errMergeMethod = errors.New("review: method must be merge, squash or rebase")
