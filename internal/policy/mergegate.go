// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"

	"gopkg.in/yaml.v3"
)

// MergeSpec is the merge: section (SC-C2): what a policy-gated PR merge from
// the review panel needs besides the built-in floor (no failing, pending or
// unknown checks, no open todos, no conflict, not a draft). A file can only
// add to that floor. The one loosening, allow_no_checks, is for a repository
// with no CI at all, and it counts only from the org file (security-lead
// G3-3, ledger 438): the project file sits in the session's .rysh/, which an
// agent can write. A project file may still say false.
type MergeSpec struct {
	Deny            *bool    `yaml:"deny"`
	Methods         []string `yaml:"methods"`
	RequireChecks   []string `yaml:"require_checks"`
	AllowNoChecks   *bool    `yaml:"allow_no_checks"`
	RequireUpToDate *bool    `yaml:"require_up_to_date"`
	// BlockOn names the security classes (SEC-REVIEW) whose findings in a
	// pull request's diff close the merge gate.
	BlockOn []string `yaml:"block_on"`
	// CI-LOOP: ci_autofix sends a failed check's log to the agent without a
	// click (org file only, like allow_no_checks); ci_max_tries caps the sends
	// per pane (1..10, lowest wins).
	CIAutofix  *bool `yaml:"ci_autofix"`
	CIMaxTries *int  `yaml:"ci_max_tries"`
	// POLICY-CODE: require_policy_check true means a pull request that
	// changes a policy file merges only when the rysh/policy check passed.
	RequirePolicyCheck *bool `yaml:"require_policy_check"`
}

// SecurityClasses are the classes merge.block_on may name.
var SecurityClasses = []string{"dependency", "risky_command", "secret"}

// MergeMethods are GitHub's three, in the order rules list them.
var MergeMethods = []string{"merge", "rebase", "squash"}

func parseMerge(node *yaml.Node) (MergeSpec, error) {
	var spec MergeSpec
	if node == nil || node.Kind == 0 {
		return spec, nil
	}
	if node.Kind != yaml.MappingNode {
		return spec, errors.New("merge: must be a mapping with deny, methods, require_checks, allow_no_checks, require_up_to_date, require_policy_check, ci_autofix, ci_max_tries and block_on")
	}
	raw, err := yaml.Marshal(node)
	if err != nil {
		return spec, fmt.Errorf("merge: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&spec); err != nil {
		return MergeSpec{}, fmt.Errorf("merge: %w", err)
	}
	for _, m := range spec.Methods {
		if !contains(MergeMethods, m) {
			return MergeSpec{}, fmt.Errorf("merge.methods: %q is not merge, rebase or squash", m)
		}
	}
	if spec.CIMaxTries != nil && (*spec.CIMaxTries < 1 || *spec.CIMaxTries > 10) {
		return MergeSpec{}, fmt.Errorf("merge.ci_max_tries: %d is not 1..10", *spec.CIMaxTries)
	}
	for _, c := range spec.BlockOn {
		if !contains(SecurityClasses, c) {
			return MergeSpec{}, fmt.Errorf("merge.block_on: %q is not secret, dependency or risky_command", c)
		}
	}
	return spec, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// MergeRules is the merge: section resolved over the project and org files.
type MergeRules struct {
	Deny            bool     `json:"deny"`
	Methods         []string `json:"methods"` // allowed; empty = none
	RequireChecks   []string `json:"require_checks"`
	AllowNoChecks   bool     `json:"allow_no_checks"`
	RequireUpToDate bool     `json:"require_up_to_date"`
	BlockOn         []string `json:"block_on"` // security classes that close the gate
	// CIAutofix and CIMaxTries are CI-LOOP's (0: the default cap).
	CIAutofix  bool `json:"ci_autofix"`
	CIMaxTries int  `json:"ci_max_tries"`
	// RequirePolicyCheck is POLICY-CODE's: a policy change needs rysh/policy.
	RequirePolicyCheck bool `json:"require_policy_check"`
	// Source is which files were read: none | project | org | org+project;
	// Hash the sha256 of their bytes (org+project joined by "+").
	Source string `json:"source"`
	Hash   string `json:"hash"`
	// Err is set when a policy failed to load: the merge gate is closed.
	Err error `json:"-"`
}

// MergeRules resolves the merge: section, strictest wins: deny from either
// file; methods intersect; require_checks union; allow_no_checks only when
// the org file says true and no file says false; require_up_to_date from
// either; require_policy_check from either; ci_autofix like allow_no_checks (org true, no file false);
// ci_max_tries the lowest set.
func (p *Policy) MergeRules() MergeRules {
	r := MergeRules{Methods: append([]string(nil), MergeMethods...), Source: "none"}
	if p == nil {
		return r
	}
	if p.Err != nil {
		return MergeRules{Source: "unreadable", Err: p.Err}
	}
	type spec struct {
		MergeSpec
		org bool
	}
	var specs []spec
	var src, hash []string
	if p.OrgActive {
		specs = append(specs, spec{p.OrgMerge, true})
		src, hash = append(src, "org"), append(hash, p.OrgHash)
	}
	if p.Loaded && p.Path != "" && (!p.OrgActive || p.projectLoaded) {
		specs = append(specs, spec{p.Merge, false})
		src, hash = append(src, "project"), append(hash, p.Hash)
	}
	if len(src) > 0 {
		r.Source, r.Hash = join(src, "+"), join(hash, "+")
	}
	allowSaid, allowFalse := false, false
	autoSaid, autoFalse := false, false
	for _, s := range specs {
		if s.Deny != nil && *s.Deny {
			r.Deny = true
		}
		if s.Methods != nil {
			var keep []string
			for _, m := range r.Methods {
				if contains(s.Methods, m) {
					keep = append(keep, m)
				}
			}
			r.Methods = keep
		}
		r.RequireChecks = unionStrings(r.RequireChecks, s.RequireChecks)
		r.BlockOn = unionStrings(r.BlockOn, s.BlockOn)
		if s.AllowNoChecks != nil {
			if *s.AllowNoChecks {
				allowSaid = allowSaid || s.org
			} else {
				allowFalse = true
			}
		}
		if s.RequireUpToDate != nil && *s.RequireUpToDate {
			r.RequireUpToDate = true
		}
		if s.RequirePolicyCheck != nil && *s.RequirePolicyCheck {
			r.RequirePolicyCheck = true
		}
		if s.CIAutofix != nil {
			if *s.CIAutofix {
				autoSaid = autoSaid || s.org
			} else {
				autoFalse = true
			}
		}
		if s.CIMaxTries != nil && (r.CIMaxTries == 0 || *s.CIMaxTries < r.CIMaxTries) {
			r.CIMaxTries = *s.CIMaxTries
		}
	}
	r.AllowNoChecks = allowSaid && !allowFalse
	r.CIAutofix = autoSaid && !autoFalse
	if r.Methods == nil {
		r.Methods = []string{}
	}
	r.RequireChecks = append([]string(nil), r.RequireChecks...)
	sort.Strings(r.RequireChecks)
	r.BlockOn = append([]string(nil), r.BlockOn...)
	sort.Strings(r.BlockOn)
	return r
}

func join(xs []string, sep string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += sep
		}
		out += x
	}
	return out
}

func fileHash(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}
