// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/bustoken"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// waitForWorkspace blocks until the session's workspace answers ws.snapshot
// with an active pane. A daemon writes its record (NATSPort) as soon as its
// bus is up, but the workspace subscribes to its inbox only after the MCP,
// Forge and prompt bootstrap, which on a large, freshly cloned repository
// can take longer than a ## line's 30 s request timeout. A command sent in
// that gap is lost: `rysh create -d` followed by `rysh script` timed out on
// its first line. So the commands that hand a session to a script wait here.
func waitForWorkspace(rec session.Record, timeout time.Duration, h daemonHandle) error {
	msg.SetSessionPrefix(rec.Name)
	nc, err := bustoken.Dial(rec.NATSPort, nats.Timeout(3*time.Second), nats.MaxReconnects(0))
	if err != nil {
		return fmt.Errorf("connect to session %q: %w", rec.Name, err)
	}
	defer nc.Close()
	return pollWorkspace(msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry()), rec.Name, timeout, h.exited)
}

// workspaceRequester is the one call pollWorkspace makes on the bus.
type workspaceRequester interface {
	Request(subject string, message interface{}, timeout time.Duration) (interface{}, error)
}

func pollWorkspace(pub workspaceRequester, name string, timeout time.Duration, exited <-chan struct{}) error {
	start := time.Now()
	deadline := start.Add(timeout)
	noted := false
	for {
		reply, err := pub.Request(msg.T("ws", "snapshot"), &msg.MsgGetWorkspaceSnapshot{}, 2*time.Second)
		if err == nil {
			if sr, ok := reply.(*msg.MsgWorkspaceSnapshotReply); ok && sr.Snapshot.ActivePaneID != "" {
				return nil
			}
		}
		select {
		case <-exited:
			return fmt.Errorf("session %q daemon exited before its workspace was ready", name)
		default:
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("session %q is up but its workspace did not answer within %s (a slow host can set RYSH_DAEMON_START_TIMEOUT, e.g. 120s)",
				name, timeout.Round(time.Second))
		}
		if !noted && time.Since(start) >= daemonStartNoteAfter {
			noted = true
			fmt.Fprintf(daemonStartNote, "session %q workspace is still starting (waiting up to %s; RYSH_DAEMON_START_TIMEOUT sets the limit)\n",
				name, timeout.Round(time.Second))
		}
		time.Sleep(200 * time.Millisecond)
	}
}
