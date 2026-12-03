// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// BP pane state (session-persist's slice of "Run this pane in Boat", contract
// out/cli-core-bp-contract.md, as built). After a move the local pane keeps its
// id, name, place and agent stamps — the local agent is stopped — and carries
// the link: boat.sandbox (the run) and boat.pane (the agent's pane in it). Boat
// runs have no ssh (NoSSH, competitor-boat product call 11-20): the sandbox's
// agent is reached through the API (boatReachRows), not a remote tab.
//
// Two rules follow:
//   - the link keys are reserved (metaKeyReserved): only ##boat move writes
//     them, granted; an agent cannot fake a link or cut one;
//   - a restart does NOT start the agent locally in a linked pane (the session
//     runs in Boat: a local resume would fork it) — resumableAgentPane.
const (
	boatMetaSandbox = "boat.sandbox"
	boatMetaPane    = "boat.pane"
)

// boatSandboxIDRe and boatPaneIDRe mirror internal/hosted's run and pane id
// rules (runIDRe, paneIDRe): a link restored from a file must be well-formed.
var (
	boatSandboxIDRe = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
	boatPaneIDRe    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// boatLinkWellFormed reports whether v is a well-formed value for link key k.
func boatLinkWellFormed(k, v string) bool {
	switch k {
	case boatMetaSandbox:
		return boatSandboxIDRe.MatchString(v)
	case boatMetaPane:
		return boatPaneIDRe.MatchString(v)
	}
	return false
}

// stampBoatLink records a pane's link to its sandbox, through the daemon's
// granted path (the keys are reserved).
func (w *WorkspaceActor) stampBoatLink(pane, sandbox, remotePane string) {
	for _, kv := range [][2]string{{boatMetaSandbox, sandbox}, {boatMetaPane, remotePane}} {
		_ = sendPaneMetaAsDaemon(w.pub, pane, kv[0], kv[1])
	}
}

// hostedRemoteArgs is the `##remote add` of a hosted run (##hosted up and
// attach). The same alias every time, so a second attach is a duplicate,
// never a second tab.
func hostedRemoteArgs(id, sshConfig string) []string {
	return []string{hosted.Alias(id), "--ssh-config", sshConfig, "--session", hosted.SessionName, "--dir", hosted.WorkDir, "--bin", "/usr/local/bin/rysh_local"}
}

// boatRunGetter is the one server call ##boat attach makes: the run's state.
type boatRunGetter interface {
	SandboxGet(ctx context.Context, id string) (hosted.Sandbox, error)
}

// boatAttachTimeout bounds ##boat attach's check.
const boatAttachTimeout = 30 * time.Second

// boatRunCheck is the check before ##boat attach shows how to reach a run: a
// well-formed id of a v1 sandbox (SandboxGet, not hosted runs) that runs.
func boatRunCheck(ctx context.Context, api boatRunGetter, id string) error {
	if !boatSandboxIDRe.MatchString(id) {
		return fmt.Errorf("%q is not a sandbox id", id)
	}
	live, err := api.SandboxGet(ctx, id)
	if err != nil {
		return err
	}
	if live.State != "running" {
		return fmt.Errorf("run %s is %s", id, live.State)
	}
	return nil
}

// boatReachRows say how to reach a moved agent through the API: a prompt per
// agent pane (or for the run), its events, one command.
func boatReachRows(id string, panes ...string) []string {
	var rows []string
	for _, p := range panes {
		rows = append(rows, fmt.Sprintf("prompt  rysh sandbox prompt %s --pane %s -- <text>", id, p))
	}
	if len(panes) == 0 {
		rows = append(rows, fmt.Sprintf("prompt  rysh sandbox prompt %s -- <text>", id))
	}
	return append(rows,
		fmt.Sprintf("follow  rysh sandbox events %s", id),
		fmt.Sprintf("run     rysh sandbox exec %s -- <command>", id))
}
