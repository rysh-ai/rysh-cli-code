// SPDX-License-Identifier: Apache-2.0

package peer

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// GUEST-LINK (T3-REST G5): the owner's side of a guest link to one thread of
// the connected board. The server holds every guest message until an owner
// or admin approves it here; only then is it a board message an agent reads.
// The token comes back once, at create, and is never stored here.

// GuestLink is a created link; Token is shown once.
type GuestLink struct {
	ID        string
	ThreadID  string
	Token     string
	URL       string
	ExpiresAt time.Time
}

// GuestThreadLink is a listed link (no token).
type GuestThreadLink struct {
	ID        string     `json:"id"`
	Board     string     `json:"board"`
	ThreadID  string     `json:"thread_id"`
	Label     string     `json:"label"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// GuestMessage is a guest's message as the owner sees it.
type GuestMessage struct {
	ID        string    `json:"id"`
	LinkID    string    `json:"link_id"`
	Board     string    `json:"board"`
	ThreadID  string    `json:"thread_id"`
	GuestName string    `json:"guest_name"`
	Text      string    `json:"text"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

func canonicalID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u != uuid.Nil && u.String() == id
}

func (c Client) workspacePath() (string, error) {
	if !canonicalID(c.Connection.Workspace) {
		return "", fmt.Errorf("invalid peer workspace")
	}
	return "/api/workspaces/" + c.Connection.Workspace, nil
}

// CreateGuestLink makes a link to the thread rooted at thread.
func (c Client) CreateGuestLink(ctx context.Context, thread string, ttl time.Duration) (GuestLink, error) {
	if !canonicalID(thread) {
		return GuestLink{}, fmt.Errorf("guest link needs a canonical thread root UUID")
	}
	path, err := c.path()
	if err != nil {
		return GuestLink{}, err
	}
	var out struct {
		Link struct {
			ID        string    `json:"id"`
			ThreadID  string    `json:"thread_id"`
			ExpiresAt time.Time `json:"expires_at"`
		} `json:"link"`
		Token   string `json:"token"`
		URLPath string `json:"url_path"`
	}
	body := map[string]any{"ttl_seconds": int64(ttl / time.Second)}
	if err := c.request(ctx, http.MethodPost, path+"/threads/"+thread+"/guest-links", body, &out); err != nil {
		return GuestLink{}, err
	}
	if out.Link.ID == "" || out.Token == "" || out.Link.ExpiresAt.IsZero() || !strings.HasPrefix(out.URLPath, "/gt#") {
		return GuestLink{}, fmt.Errorf("server did not confirm a guest link")
	}
	return GuestLink{ID: out.Link.ID, ThreadID: out.Link.ThreadID, Token: out.Token,
		URL: strings.TrimRight(c.Connection.URL, "/") + out.URLPath, ExpiresAt: out.Link.ExpiresAt}, nil
}

// GuestLinks lists the workspace's thread guest links.
func (c Client) GuestLinks(ctx context.Context) ([]GuestThreadLink, error) {
	base, err := c.workspacePath()
	if err != nil {
		return nil, err
	}
	var out struct {
		Links []GuestThreadLink `json:"links"`
	}
	err = c.request(ctx, http.MethodGet, base+"/guest-thread-links", nil, &out)
	return out.Links, err
}

// RevokeGuestLink ends a link; the server denies what it still holds.
func (c Client) RevokeGuestLink(ctx context.Context, id string) error {
	if !canonicalID(id) {
		return fmt.Errorf("guest revoke needs a canonical link UUID")
	}
	base, err := c.workspacePath()
	if err != nil {
		return err
	}
	var out map[string]any
	return c.request(ctx, http.MethodDelete, base+"/guest-thread-links/"+id, nil, &out)
}

// GuestMessages lists the workspace's guest messages, newest first.
func (c Client) GuestMessages(ctx context.Context) ([]GuestMessage, error) {
	base, err := c.workspacePath()
	if err != nil {
		return nil, err
	}
	var out struct {
		Messages []GuestMessage `json:"messages"`
	}
	err = c.request(ctx, http.MethodGet, base+"/guest-thread-messages", nil, &out)
	return out.Messages, err
}

// DecideGuestMessage approves (it becomes a board message) or denies a held message.
func (c Client) DecideGuestMessage(ctx context.Context, id string, approve bool) error {
	if !canonicalID(id) {
		return fmt.Errorf("guest approve/deny needs a canonical message UUID")
	}
	base, err := c.workspacePath()
	if err != nil {
		return err
	}
	verb := "deny"
	if approve {
		verb = "approve"
	}
	var out map[string]any
	return c.request(ctx, http.MethodPost, base+"/guest-thread-messages/"+id+"/"+verb, nil, &out)
}

// FormatGuestMessage is one line for a pane; the guest's name and text are
// remote data, so terminal controls are stripped.
func FormatGuestMessage(m GuestMessage) string {
	return fmt.Sprintf("%s %s %s thread=%s %s: %s", m.ID, m.Status, m.CreatedAt.UTC().Format(time.RFC3339), m.ThreadID,
		Display(m.GuestName), Display(m.Text))
}
