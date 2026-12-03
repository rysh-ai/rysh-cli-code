// SPDX-License-Identifier: Apache-2.0

package hosted

// Agent self-signup (rr-order-154 C13): an agent asks the server for a
// workspace and a sandbox-ci key; a person confirms by the mailed link; the
// agent's next poll collects the key, once. Both routes are public: no api key
// is sent, and the poll secret and the key never reach an error string.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// AgentSignupPending is the server's 202 answer to a signup.
type AgentSignupPending struct {
	SignupID     string    `json:"signup_id"`
	PollSecret   string    `json:"poll_secret"`
	PollURL      string    `json:"poll_url"`
	Interval     int       `json:"interval"`
	ExpiresAt    time.Time `json:"expires_at"`
	Verification string    `json:"verification,omitempty"`
}

// AgentSignupStatus is one poll's answer; APIKey is set only on "complete".
type AgentSignupStatus struct {
	Status           string `json:"status"` // pending | complete | delivered
	WorkspaceID      string `json:"workspace_id,omitempty"`
	KeyPreset        string `json:"key_preset,omitempty"`
	APIKey           string `json:"api_key,omitempty"`
	TrialUnitSeconds int64  `json:"trial_unit_seconds,omitempty"`
}

var (
	ErrSignupSlowDown = errors.New("polling too often (slow_down)")
	ErrSignupExpired  = errors.New("the sign-up expired before anyone confirmed it; start again")
	ErrSignupNotFound = errors.New("no such sign-up (wrong id, or it was already collected and purged)")
)

// AgentSignup asks for a workspace for agentName, confirmed by email's owner.
func AgentSignup(ctx context.Context, hc *http.Client, server, email, agentName string) (AgentSignupPending, error) {
	var p AgentSignupPending
	status, msg, err := signupPost(ctx, hc, server, "/api/agent/signup", map[string]string{"email": email, "agent_name": agentName}, &p)
	if err != nil {
		return p, err
	}
	switch status {
	case http.StatusAccepted, http.StatusOK:
		if p.SignupID == "" || p.PollSecret == "" {
			return p, errors.New("the server answered the sign-up without an id")
		}
		return p, nil
	case http.StatusBadRequest:
		return p, &APIError{status, "the server refused the sign-up: " + clip(msg, 200)}
	case http.StatusTooManyRequests:
		return p, &APIError{status, "too many sign-ups right now; try again later"}
	case http.StatusNotFound:
		return p, &APIError{status, "agent sign-up is not enabled on this server"}
	}
	return p, &APIError{status, fmt.Sprintf("could not complete the sign-up (HTTP %d)", status)}
}

// PollAgentSignup asks once how the sign-up stands.
func PollAgentSignup(ctx context.Context, hc *http.Client, server, signupID, pollSecret string) (AgentSignupStatus, error) {
	var s AgentSignupStatus
	status, _, err := signupPost(ctx, hc, server, "/api/agent/signup/poll", map[string]string{"signup_id": signupID, "poll_secret": pollSecret}, &s, pollSecret)
	if err != nil {
		return s, err
	}
	switch status {
	case http.StatusOK:
		return s, nil
	case http.StatusTooManyRequests:
		return s, ErrSignupSlowDown
	case http.StatusGone:
		return s, ErrSignupExpired
	case http.StatusNotFound:
		return s, ErrSignupNotFound
	}
	return s, &APIError{status, fmt.Sprintf("could not poll the sign-up (HTTP %d)", status)}
}

// signupPost sends body without credentials; out is filled on 2xx only, and
// the server's error text comes back scrubbed of secrets.
func signupPost(ctx context.Context, hc *http.Client, server, path string, body any, out any, secrets ...string) (int, string, error) {
	if err := localonly.Check("sandboxes"); err != nil {
		return 0, "", err
	}
	if err := validateServerURL(server); err != nil {
		return 0, "", err
	}
	b, err := json.Marshal(body)
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(server, "/")+path, bytes.NewReader(b))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("could not reach the server: %s", scrub(err.Error(), secrets))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return resp.StatusCode, scrub(e.Error, secrets), nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return resp.StatusCode, "", errors.New("the server answered with something that is not a sign-up record")
	}
	return resp.StatusCode, "", nil
}
