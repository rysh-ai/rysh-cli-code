// SPDX-License-Identifier: Apache-2.0

package activation

import (
	"context"
	"errors"
)

// ONBOARD-2 (sprint 0.2.30 row E): starting an onboarding template reports one
// more fixed word so M1 can count it. The words are constants here, looked up
// by exact name; a word is never built from user text (session-persist C2).

// The onboarding template names, in menu order (internal/onboardtpl).
const (
	TemplateReviewMyPR    = "review-my-pr"
	TemplateFixABug       = "fix-a-bug"
	TemplateNightlyReport = "nightly-report"
)

var templateWords = map[string]string{
	TemplateReviewMyPR:    "template:review-my-pr",
	TemplateFixABug:       "template:fix-a-bug",
	TemplateNightlyReport: "template:nightly-report",
}

// ErrUnknownTemplate is a template name outside the fixed list.
var ErrUnknownTemplate = errors.New("activation: unknown template")

// TemplateNames is the fixed list of onboarding templates, in menu order.
func TemplateNames() []string {
	return []string{TemplateReviewMyPR, TemplateFixABug, TemplateNightlyReport}
}

// TemplateWord is the activation word for a template: template:<name>.
func TemplateWord(name string) (string, error) {
	if w, ok := templateWords[name]; ok {
		return w, nil
	}
	return "", ErrUnknownTemplate
}

// ReportTemplate reports the first start of template name for c, like
// ReportAgentPane does for the first agent pane. An unknown name sends nothing.
func (r *Reporter) ReportTemplate(ctx context.Context, c Conn, name string) (Outcome, error) {
	w, err := TemplateWord(name)
	if err != nil {
		return Refused, err
	}
	return r.report(ctx, c, w)
}
