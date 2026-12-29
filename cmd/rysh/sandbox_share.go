// SPDX-License-Identifier: Apache-2.0

package main

// SH-1 C4: `sandbox share|unshare|shares` (design 097 C11 from the CLI). A
// person is named by e-mail (any case) or user id and must be a member of the
// workspace: the member list says who that is, before any share call. The
// server decides who may change the list (the creator or an admin).

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"golang.org/x/term"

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

// shareControlWarning are what the owner reads before every control grant,
// word for word as the web share panel shows them (SH-1 CB-4d, T2 3502,
// design r8 section 3d, claims SH1-CONTROL): nothing stronger, nothing left out.
var shareControlWarning = []string{
	"With control, they can ask the agents in this sandbox to do anything an agent may do without asking you first.",
	"rysh cannot see all of an agent's permission settings, and it spots a permission prompt by reading the screen, so it can miss one: their keys could answer a prompt meant for you.",
	"If rysh sees that an agent here was started with its permission prompts turned off, it will not give control, and it takes control back if one is started that way later.",
}

// shareAgentEnv are env markers an agent sets in the commands its tools run
// (claude, codex in its sandbox, gemini). Under one, the y would be the
// agent's, not the owner's (CL-2).
var shareAgentEnv = []string{"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CODEX_SANDBOX", "GEMINI_CLI"}

// controlAskable refuses a control grant the owner cannot be asked about
// (SH-1 CB-4d, T2 3504): stdin and stderr must both be terminals (CL-1: a
// piped y confirms nothing) and no agent marker may be set (CL-2). There is
// no flag that skips the question; the web share panel is the other way.
func controlAskable() error {
	const other = "; give it from the sandbox's share panel on the web"
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stderr.Fd())) {
		return errors.New("control not given: you must be asked at a terminal, and this is not one" + other)
	}
	for _, k := range shareAgentEnv {
		if os.Getenv(k) != "" {
			return errors.New("control not given: this runs inside an agent (" + k + " is set), so it cannot ask you" + other)
		}
	}
	return nil
}

// ownerConfirmsControl shows shareControlWarning and asks the owner; only y or
// yes is a confirm. It is asked on every grant and never remembered.
func ownerConfirmsControl(in io.Reader, out io.Writer) bool {
	for _, line := range shareControlWarning {
		fmt.Fprintln(out, line)
	}
	fmt.Fprint(out, "I understand. Give control this time. [y/N] ")
	answer, _ := bufio.NewReader(in).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true
	}
	return false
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
		if err := controlAskable(); err != nil {
			return 1, err
		}
		if !ownerConfirmsControl(os.Stdin, stderr) {
			return 1, errors.New("control not given: give it only after you read what it allows and answer y")
		}
	}
	if err := c.SandboxShareConfirmed(ctx, a.ID, m.UserID, access, a.Control); err != nil {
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
