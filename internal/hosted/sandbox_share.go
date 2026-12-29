// SPDX-License-Identifier: Apache-2.0

package hosted

// SH-1 C4: who a sandbox is shared with (design 097 C11). These are the
// server's hosted-run share routes; a sandbox id is its run id there. Only the
// creator or an admin can change the list; the server says so (403).

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// SandboxShare is one member's access to one sandbox: "watch" or "control".
type SandboxShare struct {
	UserID    string `json:"user_id"`
	Access    string `json:"access"`
	GrantedBy string `json:"granted_by,omitempty"`
}

// WorkspaceMember is one member of the client's workspace.
type WorkspaceMember struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`
	Name   string `json:"name"`
	Role   string `json:"role"`
}

// sharesPath is the share list of sandbox id, with userID the one member's.
// A user id is a uuid (the server's own rule), so nothing else reaches a path.
func (c *Client) sharesPath(id, userID string) (string, error) {
	if !runIDRe.MatchString(id) {
		return "", fmt.Errorf("%q is not a sandbox id", id)
	}
	p := "/api/workspaces/" + url.PathEscape(c.WorkspaceID) + "/hosted-runs/" + id + "/shares"
	if userID != "" {
		if !paneIDRe.MatchString(userID) {
			return "", fmt.Errorf("%q is not a user id", userID)
		}
		p += "/" + userID
	}
	return p, nil
}

// SandboxShares lists who sandbox id is shared with.
func (c *Client) SandboxShares(ctx context.Context, id string) ([]SandboxShare, error) {
	p, err := c.sharesPath(id, "")
	if err != nil {
		return nil, err
	}
	var out struct {
		Shares []SandboxShare `json:"shares"`
	}
	err = c.do(ctx, http.MethodGet, p, nil, nil, &out)
	return out.Shares, err
}

// SandboxShare shares sandbox id with member userID at access, with no
// confirm of the agent limits (a control grant then gets the server's 400).
func (c *Client) SandboxShare(ctx context.Context, id, userID, access string) error {
	return c.SandboxShareConfirmed(ctx, id, userID, access, false)
}

// SandboxShareConfirmed is SandboxShare with confirmAgentLimits: the owner
// confirmed, for this grant only, what control allows (SH-1 CB-4d, WD-1).
// The server requires it on every control grant and never stores it.
func (c *Client) SandboxShareConfirmed(ctx context.Context, id, userID, access string, confirmAgentLimits bool) error {
	if access != "watch" && access != "control" {
		return fmt.Errorf("access must be watch or control, not %q", access)
	}
	if !paneIDRe.MatchString(userID) {
		return fmt.Errorf("%q is not a user id", userID)
	}
	p, err := c.sharesPath(id, "")
	if err != nil {
		return err
	}
	// Client says where the grant came from (T2 3504: web|cli, for the audit).
	body := struct {
		UserID  string `json:"user_id"`
		Access  string `json:"access"`
		Client  string `json:"client"`
		Confirm bool   `json:"confirm_agent_limits,omitempty"`
	}{userID, access, "cli", confirmAgentLimits}
	return c.do(ctx, http.MethodPut, p, body, nil, nil)
}

// SandboxUnshare ends member userID's access to sandbox id.
func (c *Client) SandboxUnshare(ctx context.Context, id, userID string) error {
	if userID == "" {
		return fmt.Errorf("a user id is needed")
	}
	p, err := c.sharesPath(id, userID)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodDelete, p, nil, nil, nil)
}

// WorkspaceMembers lists the members of the client's workspace.
func (c *Client) WorkspaceMembers(ctx context.Context) ([]WorkspaceMember, error) {
	var out struct {
		Members []WorkspaceMember `json:"members"`
	}
	err := c.do(ctx, http.MethodGet, "/api/workspaces/"+url.PathEscape(c.WorkspaceID)+"/members", nil, nil, &out)
	return out.Members, err
}
