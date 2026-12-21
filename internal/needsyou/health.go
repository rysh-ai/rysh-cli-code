// SPDX-License-Identifier: Apache-2.0

package needsyou

// AGENT-HEALTH (sprint 0.2.30): the stuck-agent alarm. An agent pane that has a
// turn open but writes nothing for NoOutput, repeats the same tool call Repeat
// times in a row, or sits idle at its prompt for Idle is raised once, with the
// same per-pane cooldown and away rules as Watcher. A restart is only a nudge
// (an interrupt and the word "continue", the conversation kept) and only when
// the policy allows it; nothing here kills a process.
//
// No screen text or tool call text leaves: tool calls are compared by hash and
// an alert carries the pane's name, its id and a reason word.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// Health alert reasons.
const (
	HealthStuck = "stuck" // turn open, no output for NoOutput
	HealthLoop  = "loop"  // the same tool call Repeat times in a row
	HealthIdle  = "idle"  // no turn open, idle at the prompt for Idle
)

// ErrRestartNotAllowed is a restart asked without the restart policy on.
var ErrRestartNotAllowed = errors.New("agent health: restart is off; turn it on in notify.needs_you.agent_health.restart")

// HealthSample is one agent pane as the daemon sees it now.
type HealthSample struct {
	ID, Name     string
	TurnOpen     bool      // the agent is working on a turn
	OutputAt     time.Time // last output the pane wrote
	ToolCalls    []string  // the turn's tool calls, oldest first (hashed here, never kept)
	Waiting      string    // waitsign kind when the pane waits: shell (a command runs) or ask/allow/reply (a person); never raised
	UsageLimited bool      // the agent hit its usage limit: not stuck, waiting for a reset
}

// HealthConfig sets the alarm. Zero durations or Repeat turn that check off.
type HealthConfig struct {
	NoOutput, Idle time.Duration
	Repeat         int
	Cooldown       time.Duration
	Restart        bool // the policy allows a nudge restart
}

// On reports whether any check is on.
func (c HealthConfig) On() bool { return c.NoOutput > 0 || c.Idle > 0 || c.Repeat > 1 }

// NudgeKeys is n as the raw keys typed into the pane, in order: Escape when
// it interrupts, the fixed text, then Enter. Never ctrl+u: whatever a person
// was typing there is not wiped.
func NudgeKeys(n Nudge) [][]byte {
	var keys [][]byte
	if n.Interrupt {
		keys = append(keys, []byte{0x1b})
	}
	return append(keys, []byte(n.Text), []byte("\r"))
}

// HealthAlert is one raise to send.
type HealthAlert struct {
	ID, Name, Reason string
}

// Nudge is the restart action: interrupt the turn, then type Text. Never a kill.
type Nudge struct {
	Interrupt bool
	Text      string
}

// healthTrack is the raise a pane is in, keyed by its cause, so one cause is raised once.
type healthTrack struct {
	key     string
	alerted bool
}

// Health decides which agent panes to raise. Pure, like Watcher.
type Health struct {
	cfg       HealthConfig
	tracks    map[string]*healthTrack
	lastAlert map[string]time.Time
}

// NewHealth returns the alarm for cfg.
func NewHealth(cfg HealthConfig) *Health {
	return &Health{cfg: cfg, tracks: map[string]*healthTrack{}, lastAlert: map[string]time.Time{}}
}

// Observe takes every agent pane now and returns the raises to send. A pane
// missing from samples, or no longer stuck, looping or idle, is forgotten.
func (h *Health) Observe(now time.Time, samples []HealthSample) []HealthAlert {
	seen := make(map[string]bool, len(samples))
	var out []HealthAlert
	for _, s := range samples {
		reason, key := h.check(now, s)
		if reason == "" {
			continue
		}
		seen[s.ID] = true
		tr := h.tracks[s.ID]
		if tr == nil || tr.key != key {
			tr = &healthTrack{key: key}
			h.tracks[s.ID] = tr
		}
		if tr.alerted {
			continue
		}
		if last, ok := h.lastAlert[s.ID]; ok && now.Sub(last) < h.cfg.Cooldown {
			continue
		}
		tr.alerted = true
		h.lastAlert[s.ID] = now
		out = append(out, HealthAlert{ID: s.ID, Name: paneName(&domain.PaneSnapshot{ID: s.ID, GivenName: s.Name}), Reason: reason})
	}
	for id := range h.tracks {
		if !seen[id] {
			delete(h.tracks, id)
		}
	}
	return out
}

// check returns the pane's reason now ("" = healthy) and a key naming this
// cause, so a fresh quiet spell or a new loop is a new raise.
func (h *Health) check(now time.Time, s HealthSample) (reason, key string) {
	// Any wait is not stuck: a shell command is running, or a person is asked (the Watcher's raise, 15807 F-1).
	if s.Waiting != "" || s.UsageLimited {
		return "", ""
	}
	if s.TurnOpen && h.cfg.Repeat > 1 && len(s.ToolCalls) >= h.cfg.Repeat {
		last := sha256.Sum256([]byte(s.ToolCalls[len(s.ToolCalls)-1]))
		same := 1
		for i := len(s.ToolCalls) - 2; i >= 0 && same < h.cfg.Repeat; i-- {
			if sha256.Sum256([]byte(s.ToolCalls[i])) != last {
				break
			}
			same++
		}
		if same >= h.cfg.Repeat {
			return HealthLoop, HealthLoop + "|" + hex.EncodeToString(last[:8])
		}
	}
	quiet := now.Sub(s.OutputAt)
	switch {
	case s.TurnOpen && h.cfg.NoOutput > 0 && quiet >= h.cfg.NoOutput:
		return HealthStuck, HealthStuck + "|" + s.OutputAt.UTC().Format(time.RFC3339Nano)
	case !s.TurnOpen && h.cfg.Idle > 0 && quiet >= h.cfg.Idle:
		return HealthIdle, HealthIdle + "|" + s.OutputAt.UTC().Format(time.RFC3339Nano)
	}
	return "", ""
}

// RestartPlan is the nudge for an alert, or ErrRestartNotAllowed.
func (h *Health) RestartPlan(a HealthAlert) (Nudge, error) {
	// Idle is never nudged: the agent is at its prompt with no turn, and
	// "continue" would start work no one asked for.
	if !h.cfg.Restart || (a.Reason != HealthStuck && a.Reason != HealthLoop) {
		return Nudge{}, ErrRestartNotAllowed
	}
	return Nudge{Interrupt: true, Text: "continue"}, nil
}
