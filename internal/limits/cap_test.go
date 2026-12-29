// SPDX-License-Identifier: Apache-2.0

package limits

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// capServer answers GET /api/resource/limits with status and body, counting
// the requests.
func capServer(t *testing.T, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/resource/limits" || r.Method != http.MethodGet {
			t.Errorf("request %s %s, want GET /api/resource/limits", r.Method, r.URL.Path)
		}
		n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s, &n
}

func limitsBody(items string) string {
	return `{"plan_id":"solo","plan_name":"Solo","upgrade_url":"/pricing",` +
		`"entitlements":{"product":"rysh","plan":"solo","items":[` + items + `]}}`
}

// PR-REVIEW plan check (rysh-lead 12-23, rule 0k): a cap the plan does not
// include, and the server enforces, is refused with the plan's name and an
// upgrade line; the server is asked once and the answer kept for the session.
func TestCheckCapRefusesAnEnforcedCapThePlanLacks(t *testing.T) {
	s, n := capServer(t, http.StatusOK, limitsBody(`{"key":"pr_review","kind":"cap","value":0,"enforced":true}`))
	c := NewChecker(s.URL, "k")
	for i := 0; i < 2; i++ {
		err := c.CheckCap(PRReview, "pull request review")
		if !errors.Is(err, ErrPlanRequired) {
			t.Fatalf("CheckCap = %v, want ErrPlanRequired", err)
		}
		msg := err.Error()
		if !strings.Contains(msg, "pull request review") || !strings.Contains(msg, "Solo") || !strings.Contains(msg, "upgrade at "+s.URL+"/pricing") {
			t.Fatalf("refusal %q does not name the feature, the plan and the upgrade link", msg)
		}
	}
	if got := n.Load(); got != 1 {
		t.Fatalf("server asked %d times, want once", got)
	}
}

// Included, shadow (logged, not refused), an unknown key and a server whose
// entitlements layer is off all pass.
func TestCheckCapPassesIncludedShadowUnknownAndOff(t *testing.T) {
	for name, body := range map[string]string{
		"included": limitsBody(`{"key":"pr_review","value":1,"enforced":true}`),
		"shadow":   limitsBody(`{"key":"pr_review","value":0,"enforced":false}`),
		"unknown":  limitsBody(`{"key":"audit.export","value":0,"enforced":true}`),
		"off":      `{"plan_name":"Solo","entitlements":null}`,
	} {
		s, _ := capServer(t, http.StatusOK, body)
		if err := NewChecker(s.URL, "k").CheckCap(PRReview, "pull request review"); err != nil {
			t.Errorf("%s: CheckCap = %v, want nil", name, err)
		}
	}
}

// A 402 from the server is the plan refusal too, with its upgrade link.
func TestCheckCapRefusesOn402(t *testing.T) {
	s, _ := capServer(t, http.StatusPaymentRequired, `{"error":"plan_required","upgrade_url":"/pricing"}`)
	err := NewChecker(s.URL, "k").CheckCap(PRReview, "pull request review")
	if !errors.Is(err, ErrPlanRequired) || !strings.Contains(err.Error(), "upgrade at "+s.URL+"/pricing") {
		t.Fatalf("CheckCap on 402 = %v, want ErrPlanRequired with the upgrade link", err)
	}
}

// Fail open only when the server cannot answer (unreachable, 5xx); a key the
// server refuses (401) is refused, not waved through.
func TestCheckCapFailsOpenOnlyWhenTheServerCannotAnswer(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	url := down.URL
	down.Close()
	if err := NewChecker(url, "k").CheckCap(PRReview, "pull request review"); err != nil {
		t.Errorf("unreachable server: CheckCap = %v, want nil (fail open)", err)
	}
	s5, _ := capServer(t, http.StatusServiceUnavailable, `{"error":"entitlements unavailable"}`)
	if err := NewChecker(s5.URL, "k").CheckCap(PRReview, "pull request review"); err != nil {
		t.Errorf("503: CheckCap = %v, want nil (fail open)", err)
	}
	s4, _ := capServer(t, http.StatusUnauthorized, `{"error":"invalid key"}`)
	if err := NewChecker(s4.URL, "k").CheckCap(PRReview, "pull request review"); err == nil {
		t.Error("401: CheckCap = nil, want a refusal (the key is not accepted)")
	}
	if err := NewChecker("", "").CheckCap(PRReview, "pull request review"); err != nil {
		t.Errorf("no server configured: CheckCap = %v, want nil", err)
	}
}
