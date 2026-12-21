// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// shellrules.go — the policy's shell rules for a hook process (CURSOR-GOV,
// new_roadmap/16 ADE-G1).
//
// Cursor's agent runs its shell commands itself; rysh sees them only through
// Cursor's beforeShellExecution hook, a `rysh hook emit` process that cannot
// see the daemon's loaded policy. The daemon therefore publishes the
// restrictive shell rules — bash.deny and approval.always_gate, the org
// file's and the project's — to <rysh>/sandbox/shell-rules.json every time it
// applies the policy, and the hook reads that file. Permissive rules
// (bash.allow, auto_approve) are never published: the hook only refuses or
// asks, and leaves everything else to the agent's own approvals.
//
// A missing or unreadable file, an unknown version or key, or a file the
// daemon marked fail_closed (the policy failed to load, or a required secret
// is missing) refuses every command.

// ShellRulesFileName is the published file, under <rysh>/sandbox/.
const ShellRulesFileName = "shell-rules.json"

const shellRulesVersion = 1

// ShellRules is the on-disk hand-off.
type ShellRules struct {
	Version       int      `json:"version"`
	FailClosed    bool     `json:"fail_closed,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	OrgActive     bool     `json:"org_active,omitempty"`
	OrgBashDeny   []string `json:"org_bash_deny,omitempty"`
	BashDeny      []string `json:"bash_deny,omitempty"`
	OrgAlwaysGate []string `json:"org_always_gate,omitempty"`
	AlwaysGate    []string `json:"always_gate,omitempty"`
}

// ShellRulesPath is where the daemon publishes the shell rules for ryshDir.
func ShellRulesPath(ryshDir string) string {
	return filepath.Join(ryshDir, "sandbox", ShellRulesFileName)
}

// ShellRules is p's restrictive shell rules. A nil policy has none.
func (p *Policy) ShellRules() ShellRules {
	r := ShellRules{Version: shellRulesVersion}
	if p == nil {
		return r
	}
	r.OrgActive = p.OrgActive
	r.OrgBashDeny = append([]string(nil), p.OrgBashDeny...)
	r.BashDeny = append([]string(nil), p.BashDeny...)
	r.OrgAlwaysGate = append([]string(nil), p.OrgAlwaysGate...)
	r.AlwaysGate = append([]string(nil), p.AlwaysGate...)
	return r
}

// FailedShellRules refuses every command, saying why.
func FailedShellRules(reason string) ShellRules {
	if strings.TrimSpace(reason) == "" {
		reason = "the policy failed to load"
	}
	return ShellRules{Version: shellRulesVersion, FailClosed: true, Reason: reason}
}

// WriteShellRules writes r to path (0600, through a rename, so a reader never
// sees half a file).
func WriteShellRules(path string, r ShellRules) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+ShellRulesFileName+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// LoadShellRules reads the shell rules at path strictly; a file the daemon
// marked fail_closed is an error too.
func LoadShellRules(path string) (ShellRules, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ShellRules{}, fmt.Errorf("the policy shell rules were never published (%s is missing) — start the agent from a running rysh session", path)
		}
		return ShellRules{}, fmt.Errorf("read %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r ShellRules
	if err := dec.Decode(&r); err != nil {
		return ShellRules{}, fmt.Errorf("%s: %w", path, err)
	}
	if dec.More() {
		return ShellRules{}, fmt.Errorf("%s: more than one JSON value", path)
	}
	if r.Version != shellRulesVersion {
		return ShellRules{}, fmt.Errorf("%s: version %d, want %d", path, r.Version, shellRulesVersion)
	}
	if r.FailClosed {
		reason := r.Reason
		if reason == "" {
			reason = "the policy failed to load"
		}
		return ShellRules{}, fmt.Errorf("%s, so the shell rules are unknown — fix it and run ##policy reload", reason)
	}
	return r, nil
}

// ShellVerdict is the hook's answer for one command.
type ShellVerdict int

const (
	// ShellNoRule — no rule matched: the agent's own approvals decide.
	ShellNoRule ShellVerdict = iota
	// ShellAsk — approval.always_gate names bash: a human decides.
	ShellAsk
	// ShellDeny — bash.deny matched: the command does not run.
	ShellDeny
)

// Verdict matches cmd with the same matcher the native agent's approval gate
// uses (EvaluateToolApproval, org before project) and returns the matched
// rule's ID. The deny rules are matched on their own first: in
// EvaluateToolApproval an always_gate comes before bash.deny, which is right
// for a gate that only asks but would turn a hook's refusal into a question.
func (r ShellRules) Verdict(cmd string) (ShellVerdict, string) {
	input, _ := json.Marshal(map[string]string{"command": cmd})
	deny := &Policy{OrgActive: r.OrgActive, OrgBashDeny: r.OrgBashDeny, BashDeny: r.BashDeny}
	if action, id := deny.EvaluateToolApproval("bash", input); action == ApprovalGate {
		return ShellDeny, id
	}
	gate := &Policy{OrgActive: r.OrgActive, OrgAlwaysGate: r.OrgAlwaysGate, AlwaysGate: r.AlwaysGate}
	if action, id := gate.EvaluateToolApproval("bash", input); action == ApprovalGate {
		return ShellAsk, id
	}
	return ShellNoRule, ""
}
