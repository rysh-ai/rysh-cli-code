// SPDX-License-Identifier: Apache-2.0

// Package upstream provides HTTP helpers for fetching workspace-scoped data
// from the rysh-server using the local upstream API key.
package upstream

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/limits"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// ConnectionCredentials carries decrypted secrets plus public config for an
// external connection of a given type, fetched from the rysh-server.
type ConnectionCredentials struct {
	ConnectionID   string            `json:"connection_id"`
	WorkspaceID    string            `json:"workspace_id"`
	Name           string            `json:"name"`
	ConnectionType string            `json:"connection_type"`
	Config         map[string]string `json:"config"`
	Secrets        map[string]string `json:"secrets"`
}

// CredentialsForbiddenError is a 403 from the credentials fetch: the server
// refused this key, e.g. one belonging to an observer — channel credentials
// need the member role or higher (D-10 / E31-R piece 6). It is told apart
// from every other failure so the caller can refuse to start the channel
// instead of starting it without its token. Message is the server's own
// explanation (the "error" field of its JSON body, else the raw body).
type CredentialsForbiddenError struct{ Message string }

func (e *CredentialsForbiddenError) Error() string {
	return "fetch credentials: forbidden: " + e.Message
}

// FetchConnectionCredentials retrieves the decrypted credentials for the
// workspace's enabled connection of the given type (e.g. "slack", "whatsapp").
// Returns an error if upstream is not configured, the request fails, or the
// workspace has no enabled connection of that type.
func FetchConnectionCredentials(cfg config.Config, connType string) (*ConnectionCredentials, error) {
	if err := localonly.Check("upstream"); err != nil {
		return nil, err
	}
	if !cfg.Upstream.Enabled || cfg.Upstream.URL == "" {
		return nil, fmt.Errorf("upstream not configured")
	}
	if cfg.Upstream.APIKey == "" {
		return nil, fmt.Errorf("upstream api_key not set")
	}

	// The fetch carries the workspace key: https only (plain http to this
	// machine), over the key client — no env proxy, no redirect followed.
	base, err := CheckKeyBase(cfg.Upstream.URL)
	if err != nil {
		return nil, err
	}
	wsName := cfg.Upstream.WorkspaceName()
	url := base +
		fmt.Sprintf("/api/workspaces/%s/connections/by-type/%s/credentials", wsName, connType)

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Upstream.APIKey)

	// Bound to client so the outbound inventory (internal/localonly) still sees the call.
	client := KeyClient()
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch credentials: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusForbidden {
		var refusal struct {
			Error string `json:"error"`
		}
		msg := strings.TrimSpace(string(body))
		if json.Unmarshal(body, &refusal) == nil && refusal.Error != "" {
			msg = refusal.Error
		}
		return nil, &CredentialsForbiddenError{Message: msg}
	}
	if resp.StatusCode == http.StatusPaymentRequired {
		if line, ok := limits.RefusalLine(cfg.Upstream.URL, body); ok {
			return nil, &limits.PlanRefusal{Line: "fetch credentials: " + line}
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch credentials: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var creds ConnectionCredentials
	if err := json.Unmarshal(body, &creds); err != nil {
		return nil, fmt.Errorf("decode credentials: %w", err)
	}
	return &creds, nil
}
