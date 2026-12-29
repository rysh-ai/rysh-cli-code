// SPDX-License-Identifier: Apache-2.0

// Package approvalroute works out where an approval request goes first
// (APPROVE-ROUTE, sprint 0.2.35): the code owners of the file it changes, its
// risk, and from the policy the backup group and how long the owners have
// before it is asked too. A request with no owners goes to the team, as
// before. The route never changes who may answer.
package approvalroute

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/codeowners"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// policyGateMark is the orchestrator's citation of the rule that gated a
// call (withPolicyRule); the humanoid reads the same mark.
const policyGateMark = "[gated by policy rule "

// For is req's route, or nil for a request that is not an approve/deny
// decision. root is the repository the pane works in; owners may be nil.
func For(req *msg.MsgApprovalRequest, root string, owners *codeowners.File, pol policy.ApprovalRoute) *msg.ApprovalRoute {
	if req == nil || (req.Type != msg.ApprovalTypeDiff && req.Type != msg.ApprovalTypeDestructive) {
		return nil
	}
	high := req.Type == msg.ApprovalTypeDestructive || strings.Contains(req.Description, policyGateMark)
	r := &msg.ApprovalRoute{
		Risk:             msg.ApprovalRiskNormal,
		Backup:           pol.Backup,
		EscalateAfterSec: int(pol.After(high) / time.Second),
	}
	if high {
		r.Risk = msg.ApprovalRiskHigh
	}
	if req.Diff != nil {
		if rel, ok := inRepo(root, req.Diff.FilePath); ok {
			r.Owners = owners.OwnersOf([]string{rel})
		}
	}
	return r
}

// inRepo is path relative to root, slash-separated, when it lies inside it.
// A relative path is taken as relative to root.
func inRepo(root, path string) (string, bool) {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(root) == "" {
		return "", false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}
