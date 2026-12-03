// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// C13 agent self-signup (rr-order-154): the two public routes, no api key.
func TestAgentSignupAndPoll(t *testing.T) {
	const secret = "ps-test-only-not-a-credential"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("%s sent an Authorization header", r.URL.Path)
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/api/agent/signup":
			if body["email"] != "a@example.com" || body["agent_name"] != "bot" {
				w.WriteHeader(400)
				return
			}
			w.WriteHeader(202)
			_, _ = io.WriteString(w, `{"signup_id":"s1","poll_secret":"`+secret+`","poll_url":"/api/agent/signup/poll","interval":5,"expires_at":"2026-11-12T10:30:00Z","verification":"link"}`)
		case "/api/agent/signup/poll":
			if body["signup_id"] != "s1" || body["poll_secret"] != secret {
				w.WriteHeader(404)
				return
			}
			_, _ = io.WriteString(w, `{"status":"complete","workspace_id":"ws9","key_preset":"sandbox-ci","api_key":"rysh_test_only","trial_unit_seconds":3600}`)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	p, err := AgentSignup(ctx, nil, srv.URL, "a@example.com", "bot")
	if err != nil || p.SignupID != "s1" || p.PollSecret != secret || p.Interval != 5 || p.ExpiresAt.IsZero() {
		t.Fatalf("signup = %+v, %v", p, err)
	}
	st, err := PollAgentSignup(ctx, nil, srv.URL, "s1", secret)
	if err != nil || st.Status != "complete" || st.WorkspaceID != "ws9" || st.APIKey != "rysh_test_only" || st.TrialUnitSeconds != 3600 {
		t.Fatalf("poll = %+v, %v", st, err)
	}
}

func TestAgentSignupErrors(t *testing.T) {
	const secret = "ps-test-only-not-a-credential"
	status, msg := 0, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":"`+msg+`"}`)
	}))
	defer srv.Close()
	ctx := context.Background()
	for _, c := range []struct {
		status int
		want   error
	}{{429, ErrSignupSlowDown}, {410, ErrSignupExpired}, {404, ErrSignupNotFound}} {
		status, msg = c.status, "echo "+secret
		_, err := PollAgentSignup(ctx, nil, srv.URL, "s1", secret)
		if !errors.Is(err, c.want) {
			t.Fatalf("poll %d: %v, want %v", c.status, err, c.want)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("poll %d: the poll secret reached the error", c.status)
		}
	}
	status, msg = 400, "email is not valid"
	if _, err := AgentSignup(ctx, nil, srv.URL, "x", "bot"); err == nil || !strings.Contains(err.Error(), "email is not valid") {
		t.Fatalf("400: %v", err)
	}
	status = 429
	if _, err := AgentSignup(ctx, nil, srv.URL, "a@example.com", "bot"); err == nil || !strings.Contains(err.Error(), "too many sign-ups") {
		t.Fatalf("signup 429: %v", err)
	}
}

func TestAgentSignupRefusesClearTextServer(t *testing.T) {
	for _, u := range []string{"http://example.com", "", "ftp://x"} {
		if _, err := AgentSignup(context.Background(), nil, u, "a@example.com", "bot"); err == nil {
			t.Fatalf("%q: no error", u)
		}
		if _, err := PollAgentSignup(context.Background(), nil, u, "s1", "p"); err == nil {
			t.Fatalf("poll %q: no error", u)
		}
	}
}
