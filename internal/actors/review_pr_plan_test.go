// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/limits"
)

func reviewPRPlanOK() error { return nil }

// PR-REVIEW plan check: a plan refusal posts nothing and asks GitHub nothing;
// the refusal carries the upgrade line. A missing check refuses too.
func TestReviewPRPostChecksThePlanFirst(t *testing.T) {
	gh := &fakeReviewGH{head: rpHead}
	refuse := func() error {
		return errors.New("pull request review is not on your Solo plan — upgrade at https://rysh.ai/pricing")
	}
	_, err := reviewPRPost(context.Background(), refuse, gh, t.TempDir(), 7, rpHead, rpFindings)
	if err == nil || !strings.Contains(err.Error(), "upgrade at https://rysh.ai/pricing") || !strings.Contains(err.Error(), "nothing was posted") {
		t.Fatalf("err = %v, want the plan refusal with its upgrade line and nothing posted", err)
	}
	if len(gh.creates) != 0 || gh.prCalls != 0 {
		t.Fatalf("plan refused but GitHub was asked: creates %d, PR reads %d", len(gh.creates), gh.prCalls)
	}
	if _, err := reviewPRPost(context.Background(), nil, gh, t.TempDir(), 7, rpHead, rpFindings); err == nil || len(gh.creates) != 0 {
		t.Fatalf("no plan check: err %v, creates %d; want a refusal", err, len(gh.creates))
	}
}

// The workspace's check asks its own server for pr_review: refused when the
// plan lacks it and the server enforces it; no upstream (local only) passes.
func TestWorkspaceReviewPRPlanCheck(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"plan_name":"Solo","upgrade_url":"/pricing","entitlements":{"product":"rysh","plan":"solo",` +
			`"items":[{"key":"pr_review","value":0,"enforced":true}]}}`))
	}))
	defer s.Close()
	w := &WorkspaceActor{limitChecker: limits.NewChecker(s.URL, "k")}
	if err := w.reviewPRPlanCheck(); !errors.Is(err, limits.ErrPlanRequired) {
		t.Fatalf("reviewPRPlanCheck = %v, want ErrPlanRequired", err)
	}
	if err := (&WorkspaceActor{}).reviewPRPlanCheck(); err != nil {
		t.Fatalf("no upstream: reviewPRPlanCheck = %v, want nil", err)
	}
}
