// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"errors"

	"github.com/rysh-ai/rysh-cli-code/internal/approvals"
)

// MC-4 (security-lead ledger 324 note): whether rysh may start a server is
// never read from the project's .rysh/mcp.json — a cloned repository can ship
// that file, with any "approved" or "source" it likes. Trust is the user's
// record (internal/approvals), keyed by the store's absolute path, the server
// name and a hash of what would be launched, so a command, argument,
// environment or URL changed after the approve needs a new `##mcp approve`.

const approvalKind = "mcp"

// launchHash covers everything that decides what runs, where the server is
// dialled and how its tools are gated: transport, command, args, env, URL,
// headers, requires_approval and the tool prefix (MC-6: a later pull that
// turns requires_approval off must not ride on the old approve).
func launchHash(d ServerDef) string {
	return approvals.Hash(struct {
		Transport        string            `json:"t"`
		Command          string            `json:"c"`
		Args             []string          `json:"a"`
		Env              []string          `json:"e"`
		URL              string            `json:"u"`
		Headers          map[string]string `json:"h"`
		RequiresApproval bool              `json:"r"`
		Prefix           *string           `json:"p"`
	}{d.Transport, d.Command, d.Args, d.Env, d.URL, d.Headers, d.RequiresApproval, d.Prefix})
}

// trusted reports whether def, stored in workDir's .rysh/mcp.json, may be
// started, and why not.
func trusted(workDir string, def ServerDef) (bool, string) {
	return approvals.Check(approvalKind, StorePath(workDir), def.Name, launchHash(def), "##mcp approve "+def.Name)
}

// recordApproval stores the user's approval of def as it is now.
func recordApproval(workDir string, def ServerDef) error {
	return approvals.Record(approvalKind, StorePath(workDir), def.Name, launchHash(def))
}

// ForgetApproval drops the approval of a server removed from workDir's store by another package (registry uninstall
// of a type-mcp package, SKILL-STORE).
// With no user state to keep approvals in, nothing is trusted, so there is nothing to forget.
func ForgetApproval(workDir, name string) error {
	if err := forgetApproval(workDir, name); err != nil && !errors.Is(err, approvals.ErrNoUserState) {
		return err
	}
	return nil
}

// Approve records an approval of def in workDir's store as it is now, with no user act. For tests only (the SKILL-STORE
// registry upgrade test); production approves through `##mcp approve` in this package. TestApproveIsCalledOnlyByTests
// fails on any call from a non-test file outside internal/mcp (security-lead-rysh-code 15828 LOW-1).
func Approve(workDir string, def ServerDef) error {
	return recordApproval(workDir, def)
}

// Trusted reports whether def in workDir's store may start.
func Trusted(workDir string, def ServerDef) bool {
	ok, _ := trusted(workDir, def)
	return ok
}

// forgetApproval drops the approval of a removed server.
func forgetApproval(workDir, name string) error {
	return approvals.Forget(approvalKind, StorePath(workDir), name)
}
