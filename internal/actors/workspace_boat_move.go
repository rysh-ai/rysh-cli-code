// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/boatmove"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// BP "Run this pane in Boat" (contract root out/cli-core-bp-contract.md v2,
// agreed with boat-api): move an agent pane's repository and session into a
// new Boat sandbox and start the agent there on the same session. boatMove
// never touches the local agent: the caller stops it only after boatMove
// returns without error. On any failure the sandbox is deleted. NoSSH
// (competitor-boat product call 11-20, security-lead ledger 401): the Boat
// hosts expose no ssh, so the create asks for none and no key is kept here;
// the moved agent is reached through the API (boatReachRows).

// boatInstallRetry is how a move's calls wait out a 503 with Retry-After: a
// new sandbox installs claude at first boot (minutes; 837 s seen, up to 30
// min allowed) and the agent start answers 503 agent_installing until then
// (boat-api). 60 waits of up to a minute; the move's own deadline
// (boatMoveTimeout) bounds the whole.
var boatInstallRetry = hosted.Retry503{Max: 60, MaxWait: time.Minute}

// boatMoveClient gives a move's server client the install wait.
func boatMoveClient(api hostedAPI) hostedAPI {
	if c, ok := api.(*hosted.Client); ok {
		c.Retry = boatInstallRetry
	}
	return api
}

// errBoatMovedOn is a move whose local agent kept working after the plan.
var errBoatMovedOn = errors.New("the local agent kept working during the move (its files or session changed after the plan), so the sandbox would start from an older state: nothing was handed over; let it finish its turn, then move again")

// boatSandboxCwd is where the seed is unpacked in the sandbox (contract A).
const boatSandboxCwd = "/home/rysh/work"

// boatAPI is what a move needs from the server client.
type boatAPI interface {
	SandboxCreate(ctx context.Context, o hosted.SandboxCreateOptions) (hosted.Sandbox, error)
	SandboxSeed(ctx context.Context, id string, part int, idemPrefix string, body io.Reader) (hosted.SeedResult, error)
	SandboxStartAgent(ctx context.Context, id string, a hosted.AgentStart, idemPrefix string) (hosted.AgentStarted, error)
	SandboxPanes(ctx context.Context, id string) ([]hosted.Pane, error)
	SandboxDelete(ctx context.Context, id string) (hosted.Sandbox, error)
}

type boatMoveResult struct {
	Sandbox    hosted.Sandbox
	RemotePane string
	Seeded     hosted.SeedResult
}

// boatMove runs the move. No model key leaves this machine: a Boat v1 create
// takes none (LK, security-lead ledger 394, option b), so the moved agent
// signs in inside its sandbox.
func boatMove(ctx context.Context, api boatAPI, plan boatmove.Plan, pollEvery, timeout time.Duration) (res boatMoveResult, err error) {
	sb, err := api.SandboxCreate(ctx, hosted.SandboxCreateOptions{})
	if err != nil {
		return res, err
	}
	res.Sandbox = sb
	defer func() {
		if err != nil {
			// Nothing half-moved is left.
			_, _ = api.SandboxDelete(context.Background(), sb.ID)
		}
	}()
	idem := "move-" + sb.ID
	err = plan.WriteParts(boatmove.MaxFile, func(part int, r io.Reader) error {
		// WriteParts counts from 0; the server numbers parts from 1.
		got, err := api.SandboxSeed(ctx, sb.ID, part+1, idem, r)
		if err != nil {
			return fmt.Errorf("seed part %d: %w", part, err)
		}
		res.Seeded = got
		return nil
	})
	if err != nil {
		return res, err
	}
	started, err := api.SandboxStartAgent(ctx, sb.ID, hosted.AgentStart{
		Kind: plan.Kind, Cwd: boatSandboxCwd,
		Resume: &hosted.AgentResume{SessionID: plan.SessionID, Transcript: boatmove.TranscriptInSeed(plan.SessionID)},
	}, idem)
	if err != nil {
		return res, fmt.Errorf("start the agent: %w", err)
	}
	if err = boatWaitRunning(ctx, api, sb.ID, started.Pane, pollEvery, timeout); err != nil {
		return res, err
	}
	// The local agent ran until now: if it moved on after the plan, the
	// sandbox would resume an older session and the two would fork.
	if plan.Changed() {
		return res, errBoatMovedOn
	}
	res.RemotePane = started.Pane
	return res, nil
}

// boatWaitRunning follows the sandbox's panes until the new pane runs.
func boatWaitRunning(ctx context.Context, api boatAPI, id, pane string, every, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		panes, err := api.SandboxPanes(ctx, id)
		if err == nil {
			for _, p := range panes {
				if p.ID != pane {
					continue
				}
				switch p.Status {
				case "running", "working", "idle", "needs_you", "needs-you":
					return nil
				case "exited":
					return errors.New("the agent exited in the sandbox before it was handed over")
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the agent did not start in the sandbox within %s", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(every):
		}
	}
}
