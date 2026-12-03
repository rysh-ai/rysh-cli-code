// SPDX-License-Identifier: Apache-2.0

// Package timeline is the per-pane timeline (five-sprint plan row TL, daemon
// half; spec out/tl-daemon-spec.md): what an agent in a pane did, in order —
// prompts, replies, tool calls and their results, the approvals a person (or
// a rejection) decided, and subagents with their own calls.
//
// The exact source for a claude pane is claude's own session transcript
// (<projects>/<project>/<session>.jsonl, and per subagent
// <session>/subagents/agent-<id>.jsonl); rysh never sees a claude tool call
// otherwise. It is read, never written, and only its tail. What the timeline
// shows is a summary: one bounded line per event. Tool results, thinking and a
// tool's input beyond one named field (the command's first line, a file path,
// a pattern, a URL) are never carried, so the feed shows no more than the
// pane's own screen did, usually less.
package timeline

import (
	"strings"
	"unicode/utf8"
)

// Event kinds.
const (
	KindPrompt        = "prompt"         // a user turn (or a subagent's task)
	KindReply         = "reply"          // the agent's text
	KindToolCall      = "tool_call"      // the agent called a tool
	KindToolResult    = "tool_result"    // the call ended (error or not); its output is never carried
	KindApproval      = "approval"       // a person decided on a call, or a call was refused
	KindSubagentStart = "subagent_start" // a subagent began; its end is its parent call's tool_result
	KindAttention     = "attention"      // the pane started or stopped waiting for a person (daemon)
)

// Sources.
const (
	SourceClaude = "claude" // claude's transcript
	SourceRysh   = "rysh"   // the daemon's own record (approvals it held, attention)
)

// AgentMain is the pane's own agent; a subagent is named by its id.
const AgentMain = "main"

// MaxSummary bounds a summary, in runes (an ellipsis follows a cut).
const MaxSummary = 300

// Event is one timeline entry.
type Event struct {
	ID       string `json:"id"`   // stable across reads; clients dedup by it
	At       int64  `json:"at"`   // unix ms
	Kind     string `json:"kind"` // Kind*
	Source   string `json:"source"`
	Agent    string `json:"agent"`             // AgentMain or a subagent id
	Tool     string `json:"tool,omitempty"`    // tool_call, tool_result, approval
	CallID   string `json:"call_id,omitempty"` // links a call, its approval, its result and a subagent it started
	Summary  string `json:"summary,omitempty"`
	Error    bool   `json:"error,omitempty"`    // tool_result: the call failed
	Decision string `json:"decision,omitempty"` // approval: accept|reject; attention: on|off
	By       string `json:"by,omitempty"`       // approval: who decided (user, or the deciding rule's kind)
}

// Window keeps the events at or after since (unix ms, inclusive — a client
// passes the last next it got and drops ids it has) and, with limit > 0, only
// the newest limit of them. next is the newest event's time, or since.
func Window(evs []Event, since int64, limit int) ([]Event, int64) {
	i := 0
	for i < len(evs) && evs[i].At < since {
		i++
	}
	out := evs[i:]
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	next := since
	if len(out) > 0 {
		next = out[len(out)-1].At
	}
	return append([]Event(nil), out...), next
}

// Summary makes one clean, bounded line: line breaks and tabs become spaces,
// runs of spaces collapse, other control characters become U+FFFD, and the
// result is cut at MaxSummary runes.
func Summary(s string) string {
	var b strings.Builder
	space := false
	n := 0
	for _, r := range s {
		if r == utf8.RuneError {
			r = '�'
		}
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == ' ':
			if !space && b.Len() > 0 {
				b.WriteByte(' ')
				n++
			}
			space = true
			continue
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			r = '�'
		}
		space = false
		if n >= MaxSummary {
			return strings.TrimRight(b.String(), " ") + "…"
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimRight(b.String(), " ")
}
