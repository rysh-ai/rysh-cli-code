// SPDX-License-Identifier: Apache-2.0

package upstream

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/limits"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// RemoteShare represents a shared entity returned by the upstream server.
type RemoteShare struct {
	ID          string `json:"id"`
	ShareID     string `json:"share_id"`
	EntityType  string `json:"entity_type"`
	EntityID    string `json:"entity_id"`
	EntityAlias string `json:"entity_alias"`
	ShareMode   string `json:"share_mode"`
	State       string `json:"state"`
	Origin      string `json:"origin"`
	SessionName string `json:"session_name"`
	CreatedAt   string `json:"created_at"`
}

// FetchRemoteShares retrieves all active shares in the workspace from the
// upstream server. The workspace API key scopes the query to the key's
// workspace only.
func FetchRemoteShares(cfg config.Config) ([]RemoteShare, error) {
	if err := localonly.Check("upstream"); err != nil {
		return nil, err
	}
	if !cfg.Upstream.Enabled || cfg.Upstream.URL == "" {
		return nil, fmt.Errorf("upstream not configured")
	}
	if cfg.Upstream.APIKey == "" {
		return nil, fmt.Errorf("upstream api_key not set")
	}

	wsName := cfg.Upstream.WorkspaceName()
	url := strings.TrimRight(cfg.Upstream.URL, "/") +
		fmt.Sprintf("/api/workspaces/%s/shares/list", wsName)

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Upstream.APIKey)

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch remote shares: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusPaymentRequired {
		if line, ok := limits.RefusalLine(cfg.Upstream.URL, body); ok {
			return nil, &limits.PlanRefusal{Line: "fetch remote shares: " + line}
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch remote shares: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var result struct {
		Shares []RemoteShare `json:"shares"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("decode remote shares: %w", err)
	}
	return result.Shares, nil
}

// SC-C4 part C: the share control handover and presence (design out/sc-c4-part-c.md).

// ShareViewer is one person watching a share.
type ShareViewer struct {
	UserID      string `json:"user_id"`
	Name        string `json:"name"`
	Surface     string `json:"surface"`
	Following   bool   `json:"following"`
	Controlling bool   `json:"controlling"`
	Typing      bool   `json:"typing"`
}

// SharePresence is who watches a share now.
type SharePresence struct {
	Viewers          []ShareViewer `json:"viewers"`
	Guests           int           `json:"guests"`
	ControllerUserID string        `json:"controller_user_id"`
	SharerUserID     string        `json:"sharer_user_id"`
}

// ShareControlResult is the server's answer to a handover.
type ShareControlResult struct {
	ShareID          string `json:"share_id"`
	ControllerUserID string `json:"controller_user_id"`
	ControllerSince  string `json:"controller_since"`
}

// ShareControlError is a refused handover or presence read.
type ShareControlError struct {
	Status  int
	Message string
}

func (e *ShareControlError) Error() string { return e.Message }

// Code names the refusal for the desktop contract.
func (e *ShareControlError) Code() string {
	switch e.Status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "conflict"
	}
	return "error"
}

// shareIDOK: an id goes into a URL path as one segment, nothing else.
func shareIDOK(id string) bool {
	return id != "" && !strings.ContainsAny(id, "/?#%\\ ") && id != "." && id != ".."
}

// shareCall is one authenticated call to the share routes.
func shareCall(cfg config.Config, method, shareID, suffix string, body any, what string) ([]byte, error) {
	if err := localonly.Check("upstream"); err != nil {
		return nil, err
	}
	if !cfg.Upstream.Enabled || cfg.Upstream.URL == "" {
		return nil, fmt.Errorf("upstream not configured")
	}
	if cfg.Upstream.APIKey == "" {
		return nil, fmt.Errorf("upstream api_key not set")
	}
	if !shareIDOK(shareID) {
		return nil, fmt.Errorf("%s: %q is not a share id", what, shareID)
	}
	return apiCall(cfg, method, "/api/workspaces/"+url.PathEscape(cfg.Upstream.WorkspaceName())+
		"/shares/"+url.PathEscape(shareID)+"/"+suffix, body, what)
}

// apiCall is one authenticated call to the upstream server (local-only gated).
func apiCall(cfg config.Config, method, path string, body any, what string) ([]byte, error) {
	if err := localonly.Check("upstream"); err != nil {
		return nil, err
	}
	if !cfg.Upstream.Enabled || cfg.Upstream.URL == "" {
		return nil, fmt.Errorf("upstream not configured")
	}
	if cfg.Upstream.APIKey == "" {
		return nil, fmt.Errorf("upstream api_key not set")
	}
	u := strings.TrimRight(cfg.Upstream.URL, "/") + path
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, u, rd)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Upstream.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusPaymentRequired {
		if line, ok := limits.RefusalLine(cfg.Upstream.URL, raw); ok {
			return nil, &limits.PlanRefusal{Line: what + ": " + line}
		}
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := strings.TrimSpace(e.Error)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, &ShareControlError{Status: resp.StatusCode, Message: what + ": " + msg}
	}
	return raw, nil
}

// PostShareControl hands control of a control share to toUserID (the sharer
// gives; the controller hands back to the sharer). SC-C4 part C.
func PostShareControl(cfg config.Config, shareID, toUserID string) (ShareControlResult, error) {
	if !shareIDOK(toUserID) {
		return ShareControlResult{}, fmt.Errorf("share control: %q is not a user id", toUserID)
	}
	raw, err := shareCall(cfg, http.MethodPost, shareID, "control", map[string]string{"to_user_id": toUserID}, "share control")
	if err != nil {
		return ShareControlResult{}, err
	}
	var out ShareControlResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return ShareControlResult{}, fmt.Errorf("decode share control: %w", err)
	}
	return out, nil
}

// FetchSharePresence reads who watches a share now. SC-C4 part C.
func FetchSharePresence(cfg config.Config, shareID string) (SharePresence, error) {
	raw, err := shareCall(cfg, http.MethodGet, shareID, "presence", nil, "share presence")
	if err != nil {
		return SharePresence{}, err
	}
	var out SharePresence
	if err := json.Unmarshal(raw, &out); err != nil {
		return SharePresence{}, fmt.Errorf("decode share presence: %w", err)
	}
	return out, nil
}

// FetchMyUserID is this key's own user id on the server (GET /api/auth/me,
// the caller's own account); only the id is read, for the desktop header's
// me_user_id. SC-C4 part C.
func FetchMyUserID(cfg config.Config) (string, error) {
	raw, err := apiCall(cfg, http.MethodGet, "/api/auth/me", nil, "who am I")
	if err != nil {
		return "", err
	}
	var me struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &me); err != nil || me.ID == "" {
		return "", fmt.Errorf("who am I: the server's answer has no user id")
	}
	return me.ID, nil
}
