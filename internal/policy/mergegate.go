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
}

// MergeMethods are GitHub's three, in the order rules list them.
var MergeMethods = []string{"merge", "rebase", "squash"}

func parseMerge(node *yaml.Node) (MergeSpec, error) {
	var spec MergeSpec
	if node == nil || node.Kind == 0 {
		return spec, nil
	}
	if node.Kind != yaml.MappingNode {
		return spec, errors.New("merge: must be a mapping with deny, methods, require_checks, allow_no_checks and require_up_to_date")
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
// either.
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
	}
	r.AllowNoChecks = allowSaid && !allowFalse
	if r.Methods == nil {
		r.Methods = []string{}
	}
	r.RequireChecks = append([]string(nil), r.RequireChecks...)
	sort.Strings(r.RequireChecks)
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
