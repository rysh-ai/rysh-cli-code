// SPDX-License-Identifier: Apache-2.0

package main

// SH-1 C4: `sandbox share|unshare|shares` (design 097 C11 from the CLI). A
// person is named by e-mail (any case) or user id and must be a member of the
// workspace: the member list says who that is, before any share call. The
// server decides who may change the list (the creator or an admin).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// shareAccessWords says what a share allows, in the web share panel's words.
func shareAccessWords(access string) string {
	switch access {
	case "control":
		return "can steer the agent, which can run commands in this sandbox"
	case "watch":
		return "can watch"
	}
	return access
}

// shareErr says a 404 in words: the share routes answer 404 when sharing is
// off for the workspace, and for a sandbox the caller cannot see.
func shareErr(id string, err error) error {
	var ae *hosted.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return fmt.Errorf("sandbox %s: not found, or sharing is not on for this workspace", id)
	}
	return err
}

// findMember is the member named by who: an e-mail (any case) or a user id.
func findMember(members []hosted.WorkspaceMember, who string) (hosted.WorkspaceMember, error) {
	for _, m := range members {
		if strings.Contains(who, "@") && strings.EqualFold(m.Email, who) || !strings.Contains(who, "@") && m.UserID == who {
			return m, nil
		}
	}
	return hosted.WorkspaceMember{}, fmt.Errorf("%s is not a member of this workspace", who)
}

// memberLabel is a member's e-mail, or their user id when it has none.
func memberLabel(m hosted.WorkspaceMember) string {
	if m.Email != "" {
		return m.Email
	}
	return m.UserID
}

// sandboxShareDo runs share, unshare and shares.
func sandboxShareDo(ctx context.Context, c *hosted.Client, a sandboxArgs, stdout, stderr io.Writer) (int, error) {
	if a.Sub == "shares" {
		return sandboxSharesList(ctx, c, a, stdout)
	}
	members, err := c.WorkspaceMembers(ctx)
	if err != nil {
		return 1, err
	}
	m, err := findMember(members, a.Name)
	if err != nil {
		return 1, err
	}
	if a.Sub == "unshare" {
		if err := c.SandboxUnshare(ctx, a.ID, m.UserID); err != nil {
			return 1, shareErr(a.ID, err)
		}
		fmt.Fprintf(stdout, "sandbox %s is no longer shared with %s\n", a.ID, memberLabel(m))
		return 0, nil
	}
	access := "watch"
	if a.Control {
		access = "control"
	}
	if err := c.SandboxShare(ctx, a.ID, m.UserID, access); err != nil {
		return 1, shareErr(a.ID, err)
	}
	fmt.Fprintf(stdout, "shared sandbox %s with %s: %s\n", a.ID, memberLabel(m), shareAccessWords(access))
	return 0, nil
}

// sandboxSharesList prints who a sandbox is shared with, by e-mail where the
// member list has one (a member who left shows as their user id).
func sandboxSharesList(ctx context.Context, c *hosted.Client, a sandboxArgs, stdout io.Writer) (int, error) {
	list, err := c.SandboxShares(ctx, a.ID)
	if err != nil {
		return 1, shareErr(a.ID, err)
	}
	if a.JSON {
		if list == nil {
			list = []hosted.SandboxShare{}
		}
		b, _ := json.Marshal(list)
		fmt.Fprintln(stdout, string(b))
		return 0, nil
	}
	if len(list) == 0 {
		fmt.Fprintf(stdout, "sandbox %s is not shared with anyone\n", a.ID)
		return 0, nil
	}
	members, _ := c.WorkspaceMembers(ctx) // names only: without them, user ids
	for _, s := range list {
		label := s.UserID
		if m, err := findMember(members, s.UserID); err == nil {
			label = memberLabel(m)
		}
		fmt.Fprintf(stdout, "%s\t%s\n", label, shareAccessWords(s.Access))
	}
	return 0, nil
}
