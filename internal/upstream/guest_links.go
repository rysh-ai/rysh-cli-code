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
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// CW-N1 (root out/cw-n1-design.md A.1, server section C.1): an artifact link
// is a guest link of a share bound to one artifact. The token comes back once
// and is never logged here.

// ArtifactLink is a created artifact link.
type ArtifactLink struct {
	LinkID    string
	Token     string
	ExpiresAt time.Time
}

// ArtifactLinkError is a refused create or revoke.
type ArtifactLinkError struct {
	Status  int
	Message string
}

func (e *ArtifactLinkError) Error() string { return e.Message }

// Code names the refusal for the desktop contract.
func (e *ArtifactLinkError) Code() string {
	switch e.Status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusTooManyRequests:
		return "too_many"
	case http.StatusPaymentRequired:
		return "plan_limit"
	}
	return "error"
}

// CreateArtifactLink creates a guest link of shareID bound to artifact name.
func CreateArtifactLink(cfg config.Config, shareID, name, label string, ttl time.Duration) (ArtifactLink, error) {
	body := map[string]any{"artifact_name": name, "ttl_seconds": int64(ttl / time.Second)}
	if label != "" {
		body["label"] = label
	}
	if !shareIDOK(shareID) {
		return ArtifactLink{}, fmt.Errorf("publish: %q is not a share id", shareID)
	}
	raw, err := guestLinkCall(cfg, http.MethodPost, "/shares/"+url.PathEscape(shareID)+"/guest-links", body, http.StatusCreated, "publish")
	if err != nil {
		return ArtifactLink{}, err
	}
	var out struct {
		Link struct {
			ID        string    `json:"id"`
			ExpiresAt time.Time `json:"expires_at"`
		} `json:"link"`
		Token string `json:"token"`
	}
	if json.Unmarshal(raw, &out) != nil || out.Link.ID == "" || out.Token == "" || out.Link.ExpiresAt.IsZero() {
		return ArtifactLink{}, fmt.Errorf("publish: the server's answer has no link")
	}
	return ArtifactLink{LinkID: out.Link.ID, Token: out.Token, ExpiresAt: out.Link.ExpiresAt}, nil
}

// DeleteGuestLink revokes a guest link by id.
func DeleteGuestLink(cfg config.Config, linkID string) error {
	if !shareIDOK(linkID) {
		return fmt.Errorf("revoke: %q is not a link id", linkID)
	}
	_, err := guestLinkCall(cfg, http.MethodDelete, "/guest-links/"+url.PathEscape(linkID), nil, 0, "revoke")
	return err
}

// guestLinkCall is one authenticated call under /api/workspaces/<ws>; want 0
// takes any 2xx.
func guestLinkCall(cfg config.Config, method, path string, body any, want int, what string) ([]byte, error) {
	if err := localonly.Check("upstream"); err != nil {
		return nil, err
	}
	if !cfg.Upstream.Enabled || cfg.Upstream.URL == "" {
		return nil, fmt.Errorf("upstream not configured")
	}
	if cfg.Upstream.APIKey == "" {
		return nil, fmt.Errorf("upstream api_key not set")
	}
	u := strings.TrimRight(cfg.Upstream.URL, "/") + "/api/workspaces/" + url.PathEscape(cfg.Upstream.WorkspaceName()) + path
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
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if (want != 0 && resp.StatusCode != want) || resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		m := strings.TrimSpace(e.Error)
		switch {
		case resp.StatusCode == http.StatusForbidden:
			m = "only a workspace owner or admin can publish a link"
		case m == "":
			m = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, &ArtifactLinkError{Status: resp.StatusCode, Message: what + ": " + m}
	}
	return raw, nil
}

// ArtifactPageURL is the page a viewer opens: <server>/ga#<token>.
func ArtifactPageURL(cfg config.Config, token string) string {
	return strings.TrimRight(cfg.Upstream.URL, "/") + "/ga#" + token
}
