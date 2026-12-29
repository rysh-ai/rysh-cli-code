// SPDX-License-Identifier: Apache-2.0

package actors

// team_approvals_route.go — APPROVE-ROUTE (sprint 0.2.35), the daemon half:
// the team approvals bridge asks this hook where a request goes first. It
// runs off the mailbox, so it reads only its captures and the files on disk:
// the repository's CODEOWNERS and the policy's approval.route, both read
// again at each request, so an edit counts from the next one.

import (
	"log/slog"

	"github.com/rysh-ai/rysh-cli-code/internal/approvalroute"
	"github.com/rysh-ai/rysh-cli-code/internal/codeowners"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// teamApprovalsRouteFor is the bridge's Route hook. root is the workspace's
// repository root ("" when it is not a git checkout: no owners); pol reads
// the policy as it is on disk now.
func teamApprovalsRouteFor(root string, pol func() *policy.Policy) func(string, msg.MsgApprovalRequest) *msg.ApprovalRoute {
	return func(_ string, r msg.MsgApprovalRequest) *msg.ApprovalRoute {
		var owners *codeowners.File
		if root != "" {
			f, err := codeowners.Load(root)
			if err != nil {
				slog.Info("team approvals: CODEOWNERS not read; the request goes to the team", "err", err)
			}
			owners = f
		}
		var route policy.ApprovalRoute
		if p := pol(); p != nil {
			route = p.Route
		}
		return approvalroute.For(&r, root, owners, route)
	}
}
