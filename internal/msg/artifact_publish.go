// SPDX-License-Identifier: Apache-2.0

package msg

// CW-N1 (root out/cw-n1-design.md, security-lead ledger 1174): publish an
// artifact by link, and the comment queue, for the desktop app.

// MsgArtifactPublishRequest asks the workspace to publish PaneID's artifact
// Name as a guest link of the share that holds the pane.
type MsgArtifactPublishRequest struct {
	PaneID     string `json:"pane_id"`
	Name       string `json:"name"`
	TTLSeconds int64  `json:"ttl_seconds"`
	Label      string `json:"label,omitempty"`
	Comments   bool   `json:"comments"`
}

// MsgArtifactPublishReply: URL (shown once, to the asking client only),
// LinkID and ExpiresAt on success; Code and Error otherwise.
type MsgArtifactPublishReply struct {
	URL       string `json:"url,omitempty"`
	LinkID    string `json:"link_id,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Code      string `json:"code,omitempty"`
	Error     string `json:"error,omitempty"`
}

// MsgArtifactCommentsEvent tells local clients that a comment is queued for
// a published artifact. It carries no comment text.
type MsgArtifactCommentsEvent struct {
	ShareID string `json:"share_id"`
	PaneID  string `json:"pane_id"`
	Name    string `json:"name"`
	Queued  int    `json:"queued"`
}
