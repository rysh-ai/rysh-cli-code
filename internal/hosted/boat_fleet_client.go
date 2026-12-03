// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// FL-1 fleet move: the batch agent start agreed with boat-api (rule 0k picks
// a-c, 2026-11-19; design root out/fl-1-design.md). One POST starts every
// agent of a moved tab, with the bounded layout doc; one Idempotency-Key.

var fleetKeyRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// MaxFleetAgents is the server's cap on agents in one batch start.
const MaxFleetAgents = 8

// MaxFleetLayout is the server's cap on the layout doc.
const MaxFleetLayout = 16 << 10

// FleetAgentStart is one agent of a batch start.
type FleetAgentStart struct {
	Key    string       `json:"key"`
	Kind   string       `json:"kind"`
	Cwd    string       `json:"cwd"`
	Resume *AgentResume `json:"resume,omitempty"`
}

// FleetStart is the batch start body.
type FleetStart struct {
	Layout json.RawMessage   `json:"layout"`
	Agents []FleetAgentStart `json:"agents"`
}

// FleetPaneStarted is one pane the batch made.
type FleetPaneStarted struct {
	Key   string `json:"key"`
	Pane  string `json:"pane"`
	State string `json:"state"`
}

// FleetStarted is the batch start's answer.
type FleetStarted struct {
	Panes []FleetPaneStarted `json:"panes"`
}

// Validate refuses what the server would refuse (unknown fields, more than
// MaxFleetAgents, a layout over MaxFleetLayout), before any request.
func (f FleetStart) Validate() error {
	switch {
	case len(f.Agents) == 0:
		return errors.New("the fleet has no agent pane to start")
	case len(f.Agents) > MaxFleetAgents:
		return fmt.Errorf("the fleet has %d agents; Boat starts at most %d", len(f.Agents), MaxFleetAgents)
	case len(f.Layout) == 0 || !json.Valid(f.Layout):
		return errors.New("the fleet's layout is not a JSON document")
	case len(f.Layout) > MaxFleetLayout:
		return fmt.Errorf("the fleet's layout is %d bytes; Boat takes at most %d", len(f.Layout), MaxFleetLayout)
	}
	seen := map[string]bool{}
	for _, a := range f.Agents {
		if !fleetKeyRe.MatchString(a.Key) || seen[a.Key] {
			return fmt.Errorf("agent key %q: not a valid pane key, or named twice", a.Key)
		}
		seen[a.Key] = true
		if err := (AgentStart{Kind: a.Kind, Cwd: a.Cwd, Resume: a.Resume}).Validate(); err != nil {
			return fmt.Errorf("agent %s: %w", a.Key, err)
		}
		// The server reads a moved transcript only under .rysh-move/ at the
		// seed's top (boat-api), where boatmove.TranscriptInSeed puts it.
		if a.Resume != nil && !strings.HasPrefix(a.Resume.Transcript, ".rysh-move/") {
			return fmt.Errorf("agent %s: transcript %q is not under .rysh-move/", a.Key, a.Resume.Transcript)
		}
	}
	return nil
}

// SandboxStartFleet starts every agent of a moved fleet in one call;
// idemPrefix is the move's idempotency key prefix.
func (c *Client) SandboxStartFleet(ctx context.Context, id string, f FleetStart, idemPrefix string) (FleetStarted, error) {
	if err := f.Validate(); err != nil {
		return FleetStarted{}, err
	}
	p, err := c.sandboxPath(id, "agents")
	if err != nil {
		return FleetStarted{}, err
	}
	var out FleetStarted
	err = c.do(ctx, http.MethodPost, p, f, http.Header{"Idempotency-Key": {idemPrefix + "-fleet"}}, &out)
	return out, err
}
