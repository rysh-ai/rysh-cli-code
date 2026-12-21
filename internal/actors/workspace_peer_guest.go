// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/peer"
)

// peerGuestCommand is "##peer guest ..." (GUEST-LINK, T3-REST G5): a 24 h
// guest link to one thread of the connected board, and the owner's approve
// or deny of what a guest sends. The server needs an owner or admin key.
func (w *WorkspaceActor) peerGuestCommand(ctx context.Context, client peer.Client, p peer.Args) *msg.MsgCLIResponse {
	fail := func(err error) *msg.MsgCLIResponse { return &msg.MsgCLIResponse{Error: err.Error()} }
	encode := func(value any) *msg.MsgCLIResponse {
		data, err := json.Marshal(value)
		if err != nil {
			return fail(err)
		}
		return &msg.MsgCLIResponse{OK: true, Output: string(data) + "\n"}
	}
	switch p.Guest {
	case "link":
		link, err := client.CreateGuestLink(ctx, p.Target, p.TTL)
		if err != nil {
			return fail(err)
		}
		if p.JSON {
			return encode(link)
		}
		return &msg.MsgCLIResponse{OK: true, Output: fmt.Sprintf("guest link (shown once): %s\nid=%s thread=%s expires=%s\n"+
			"The guest sees every message of this thread, including agent output, until it expires or ##peer guest revoke %s.\n"+
			"What the guest sends waits for you: ##peer guest held, then approve <id> or deny <id>.\n",
			link.URL, link.ID, link.ThreadID, link.ExpiresAt.UTC().Format(time.RFC3339), link.ID)}
	case "links":
		links, err := client.GuestLinks(ctx)
		if err != nil {
			return fail(err)
		}
		if p.JSON {
			return encode(links)
		}
		var out strings.Builder
		for _, l := range links {
			state := "live"
			if l.RevokedAt != nil {
				state = "revoked"
			} else if !time.Now().Before(l.ExpiresAt) {
				state = "expired"
			}
			fmt.Fprintf(&out, "%s %s board=%s thread=%s expires=%s %s\n", l.ID, state, l.Board, l.ThreadID,
				l.ExpiresAt.UTC().Format(time.RFC3339), peer.Display(l.Label))
		}
		fmt.Fprintf(&out, "%d guest link(s)\n", len(links))
		return &msg.MsgCLIResponse{OK: true, Output: out.String()}
	case "revoke":
		if err := client.RevokeGuestLink(ctx, p.Target); err != nil {
			return fail(err)
		}
		return &msg.MsgCLIResponse{OK: true, Output: "guest link revoked; its held messages are denied\n"}
	case "held":
		messages, err := client.GuestMessages(ctx)
		if err != nil {
			return fail(err)
		}
		if p.JSON {
			return encode(messages)
		}
		var out strings.Builder
		for _, m := range messages {
			out.WriteString(peer.FormatGuestMessage(m))
			out.WriteByte('\n')
		}
		fmt.Fprintf(&out, "%d guest message(s)\n", len(messages))
		return &msg.MsgCLIResponse{OK: true, Output: out.String()}
	case "approve", "deny":
		if err := client.DecideGuestMessage(ctx, p.Target, p.Guest == "approve"); err != nil {
			return fail(err)
		}
		if p.Guest == "approve" {
			return &msg.MsgCLIResponse{OK: true, Output: "guest message approved: it is now on the board\n"}
		}
		return &msg.MsgCLIResponse{OK: true, Output: "guest message denied\n"}
	}
	return fail(fmt.Errorf("unsupported peer guest command"))
}
