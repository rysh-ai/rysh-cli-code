// SPDX-License-Identifier: Apache-2.0

package policytest

// The policy PR check (POLICY-CODE, sprint 0.2.35): a pull request that
// changes a policy file is dry-run against its base before it merges. Every
// bash.deny rule of either file becomes a probe command, so the check needs
// no transcripts; calls handed in are replayed as well. An always_gate rule
// matches the tool name, not the command, so any one command probes it.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// CheckOptions are one policy PR check's inputs.
type CheckOptions struct {
	BasePath string // the policy file at the PR base; missing: the PR adds the file
	HeadPath string // the policy file at the PR head
	Org      bool   // the file is the org policy: a change that loosens fails
	Calls    []Call // calls to replay as well (claude's transcripts); may be nil
}

// CheckResult is a policy PR check's result.
type CheckResult struct {
	Report
	Probes int      // probe commands made from the two files' rules
	Fail   []string // why the check fails; empty: it passes
}

// probeAgent names the calls Check makes from the rules.
const probeAgent = "policy-rule"

// Check dry-runs the head policy file against the base one. A head file that
// is missing or does not parse is an error, as it fails closed at load; so is
// a base that does not parse, since nothing can be compared with it.
func Check(o CheckOptions) (CheckResult, error) {
	head, err := LoadCandidate(o.HeadPath)
	if err != nil {
		return CheckResult{}, err
	}
	base := policy.Empty()
	if _, serr := os.Stat(o.BasePath); strings.TrimSpace(o.BasePath) != "" && !errors.Is(serr, os.ErrNotExist) {
		if base, err = LoadCandidate(o.BasePath); err != nil {
			return CheckResult{}, fmt.Errorf("base: %w", err)
		}
	}
	probes := probeCalls(base, head)
	calls := append(probes, o.Calls...)
	r := CheckResult{Report: Replay(base, head, calls), Probes: len(probes)}
	if o.Org {
		for _, row := range r.Looser {
			r.Fail = append(r.Fail, fmt.Sprintf("org policy loosened: %s -> %s for %q (%s)", row.Now, row.Then, row.Command, row.Rule))
		}
	}
	return r, nil
}

// gateProbe is the command that probes the always_gate rules.
const gateProbe = "true"

// probeCalls is one command per distinct bash.deny rule of either policy (the
// rule's glob with each '*' standing for "x", which the rule itself matches),
// and gateProbe when either policy has an always_gate rule.
func probeCalls(ps ...*policy.Policy) []Call {
	seen := map[string]bool{}
	var out []Call
	add := func(cmd string) {
		if cmd == "" || seen[cmd] {
			return
		}
		seen[cmd] = true
		out = append(out, Call{Agent: probeAgent, Tool: "Bash", Command: cmd})
	}
	gates := false
	for _, p := range ps {
		sr := p.ShellRules()
		for _, list := range [][]string{sr.OrgBashDeny, sr.BashDeny} {
			for _, pat := range list {
				add(strings.ReplaceAll(strings.TrimSpace(pat), "*", "x"))
			}
		}
		gates = gates || len(sr.OrgAlwaysGate)+len(sr.AlwaysGate) > 0
	}
	if gates {
		add(gateProbe)
	}
	return out
}

// Format writes c for a person: the replay, then why it fails, if it does.
func (c CheckResult) Format(w io.Writer, redact func(string) string, max int) {
	fmt.Fprintf(w, "policy check: %d rule probe(s), %d other call(s)\n", c.Probes, c.Calls-c.Probes)
	c.Report.Format(w, redact, max)
	fmt.Fprintln(w, "note: a multi-line command is judged by the shell rules as one string, as the hooks judge it")
	if len(c.Fail) == 0 {
		fmt.Fprintln(w, "PASS")
		return
	}
	for _, f := range c.Fail {
		fmt.Fprintf(w, "FAIL %s\n", redact(f))
	}
}
