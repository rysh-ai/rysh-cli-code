// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	// handoffTaskMax caps the task text one hand-off carries.
	handoffTaskMax = 2000
	// handoffPerHour bounds hand-offs per role agent, so two roles cannot
	// keep handing a task back and forth.
	handoffPerHour = 10
)

// HandoffTool hands a task to another role agent (G15a). It reaches only the
// roles in the skill file's role.handoff list; send delivers it through the
// humanoid registry, which also checks the policy and that the role runs.
type HandoffTool struct {
	allowed []string
	send    func(role, task string) error
	now     func() time.Time

	mu   sync.Mutex
	sent []time.Time
}

// HandoffParams are the tool's arguments.
type HandoffParams struct {
	Role string `json:"role"`
	Task string `json:"task"`
}

// NewHandoffTool returns the tool for the roles in allowed.
func NewHandoffTool(allowed []string, send func(role, task string) error) *HandoffTool {
	return &HandoffTool{allowed: allowed, send: send, now: time.Now}
}

func (t *HandoffTool) Spec() ToolSpec {
	schema := json.RawMessage(`{
  "type": "object",
  "properties": {
    "role": {"type": "string", "description": "The role agent to hand the task to"},
    "task": {"type": "string", "description": "What the other role should do, in plain words"}
  },
  "required": ["role", "task"]
}`)
	desc := "Hand a task to another role agent. It arrives as a prompt from you."
	if len(t.allowed) > 0 {
		desc += " Roles you may hand to: " + strings.Join(t.allowed, ", ") + "."
	}
	return ToolSpec{Name: "handoff", Description: desc, Parameters: schema}
}

// RequiresApproval is false: a hand-off only delivers a prompt to another
// role agent, whose own gates (Slack approval, policy) still apply.
func (t *HandoffTool) RequiresApproval(_ json.RawMessage) bool { return false }

// cleanTask keeps a task to one plain line of at most handoffTaskMax runes.
func cleanTask(s string) string { return CleanLine(s, handoffTaskMax) }

// CleanLine keeps text to one plain line: control and format characters and
// brackets become spaces, runs of space collapse, and it is capped at max
// runes. Role hand-offs, role tasks and company event lines (G15a/G15b) use
// it for text that becomes part of a role's prompt.
func CleanLine(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '[' || r == ']' || r == unicode.ReplacementChar {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max])
	}
	return s
}

func (t *HandoffTool) Execute(_ context.Context, params json.RawMessage) (*ToolOutput, error) {
	var p HandoffParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid handoff params: %w", err)
	}
	if !slices.Contains(t.allowed, p.Role) {
		if len(t.allowed) == 0 {
			return ErrOutputf(ErrKindPermissionDenied, "this role may not hand tasks to other roles"), nil
		}
		return ErrOutputf(ErrKindPermissionDenied, "role %q is not one you may hand to (%s)", p.Role, strings.Join(t.allowed, ", ")), nil
	}
	task := cleanTask(p.Task)
	if task == "" {
		return ErrOutput(ErrKindValidation, "task is required"), nil
	}
	t.mu.Lock()
	now := t.now()
	recent := t.sent[:0]
	for _, at := range t.sent {
		if now.Sub(at) < time.Hour {
			recent = append(recent, at)
		}
	}
	t.sent = recent
	if len(t.sent) >= handoffPerHour {
		t.mu.Unlock()
		return ErrOutputf(ErrKindPermissionDenied, "hand-off limit reached (%d an hour); try again later", handoffPerHour), nil
	}
	t.sent = append(t.sent, now)
	t.mu.Unlock()
	if err := t.send(p.Role, task); err != nil {
		return ErrOutputf(ErrKindInternal, "hand-off to %s failed: %v", p.Role, err), nil
	}
	return &ToolOutput{Content: fmt.Sprintf("handed to %s", p.Role)}, nil
}
