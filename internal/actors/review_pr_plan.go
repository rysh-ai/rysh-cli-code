// SPDX-License-Identifier: Apache-2.0

package actors

import "github.com/rysh-ai/rysh-cli-code/internal/limits"

// reviewPRPlanCheck is the plan check a pull request review passes before
// anything reaches GitHub: the daemon posts with the user's GitHub token, so
// the server never sees the review and only this asks it for pr_review
// (rysh-tiers sellability 12-22: the key had no check). No upstream (local
// only, or none configured) has no plan to ask and passes.
func (w *WorkspaceActor) reviewPRPlanCheck() error {
	if w.limitChecker == nil {
		return nil
	}
	return w.limitChecker.CheckCap(limits.PRReview, "pull request review")
}
