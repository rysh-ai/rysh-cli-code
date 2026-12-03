// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/timeline"
)

// pane_timeline.go — the per-pane timeline (five-sprint plan row TL, daemon
// half; spec out/tl-daemon-spec.md). A pane's timeline is its claude's session
// transcript (the session the pane follows in claude.session_id, RC-2) merged
// with the daemon's own events for the pane (timeline.Daemon: approvals the
// daemon held, attention edges). Read-only: nothing here writes a transcript,
// the pane or its meta.

// paneTimelineResult is what ##pane timeline --json and the web door's
// pane_timeline answer.
type paneTimelineResult struct {
	// Source is where the agent's events came from: "claude" (its
	// transcript), or "rysh" when only the daemon's own events are there —
	// Note says why.
	Source  string           `json:"source"`
	Session string           `json:"session,omitempty"` // the claude session read
	Events  []timeline.Event `json:"events"`
	Next    int64            `json:"next_since"` // pass back as since; drop ids already shown
	Note    string           `json:"note,omitempty"`
	// Via is the remote host alias a Boat (remote-host) pane's timeline was
	// read through; empty for a local pane.
	Via string `json:"via,omitempty"`
}

// paneTimeline builds a pane's timeline window. since is unix ms (inclusive),
// limit keeps the newest events (0: all within the transcript tail read).
func paneTimeline(snap domain.PaneSnapshot, rec *timeline.Recorder, since int64, limit int) paneTimelineResult {
	res := paneTimelineResult{Source: timeline.SourceRysh}
	var agent []timeline.Event
	sid := strings.TrimSpace(snap.Meta[metaClaudeSessionID])
	switch path := claudeTranscriptPath(sid); {
	case !canonicalUUID(sid):
		res.Note = "no claude session recorded for this pane"
	case path == "":
		res.Note = "transcript not found for claude session " + sid
	default:
		evs, err := timeline.ReadClaudeSession(path, timeline.Options{})
		if err != nil {
			res.Note = "transcript unreadable for claude session " + sid // never the path: it names the home directory
			break
		}
		agent, res.Source, res.Session = evs, timeline.SourceClaude, sid
	}
	res.Events, res.Next = timeline.Window(timeline.Merge(agent, rec.Events(snap.ID)), since, limit)
	if res.Events == nil {
		res.Events = []timeline.Event{}
	}
	return res
}

// canonicalUUID accepts only the lower-case 8-4-4-4-12 form, so a session id
// taken from pane meta can never be a glob or a path.
func canonicalUUID(s string) bool {
	u, err := uuid.Parse(s)
	return err == nil && u.String() == s
}

// claudeTranscriptPath finds <projects>/<any project>/<sid>.jsonl, the newest
// when claude filed the session under more than one project.
func claudeTranscriptPath(sid string) string {
	if !canonicalUUID(sid) {
		return ""
	}
	dir := claudeProjectsDir()
	if dir == "" {
		return ""
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*", sid+".jsonl"))
	best, bestMod := "", int64(0)
	for _, m := range matches {
		st, err := os.Stat(m)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if mod := st.ModTime().UnixNano(); best == "" || mod > bestMod {
			best, bestMod = m, mod
		}
	}
	return best
}

// ClaudeTranscriptPath is claudeTranscriptPath for the MCP tool
// read_transcript (C3-ON): "" unless sid is a canonical uuid with a file.
func ClaudeTranscriptPath(sid string) string { return claudeTranscriptPath(sid) }

// timelineApprovalBy names who answered a held approval.
func timelineApprovalBy(reason string) string {
	if strings.HasPrefix(reason, "withdrawn") {
		return "withdrawn"
	}
	return "user"
}

// noteTimelineAttention records an attention edge: on (with the new reason)
// or off (with the reason that ended).
func (p *PaneActor) noteTimelineAttention(before, after string) {
	e := timeline.Event{Kind: timeline.KindAttention, Decision: "on", Summary: after}
	if after == "" {
		e.Decision, e.Summary = "off", before
	}
	timeline.Daemon.Add(p.id, e)
}

// paneTimelineTextLimit is how many events the line form shows by default.
const paneTimelineTextLimit = 50

const paneTimelineUsage = "##pane timeline [--pane <ref>] [--since <unix ms>] [--limit <n>] [--json]"

// handlePaneTimelineCommand implements ##pane timeline: the pane's timeline
// (default the pane the command came from), as JSON or one line per event.
func (w *WorkspaceActor) handlePaneTimelineCommand(out *strings.Builder, paneID string, args []string) {
	rest, ref := splitPaneTarget(args, paneID)
	rest, asJSON := extractBoolArg(rest, "--json")
	rest, sinceArg := extractStringArg(rest, "--since")
	rest, limitArg := extractStringArg(rest, "--limit")
	if len(rest) > 0 {
		ryshWriter(out).UsageLine(paneTimelineUsage)
		w.failRyshUsage("usage: %s", paneTimelineUsage)
		return
	}
	since, err1 := parseNonNegative(sinceArg)
	limit, err2 := parseNonNegative(limitArg)
	if err1 != nil || err2 != nil {
		ryshWriter(out).UsageLine(paneTimelineUsage)
		w.failRyshUsage("--since and --limit take a number")
		return
	}
	target := ref
	if ref != "" && ref != paneID {
		target = w.resolvePaneID(ref)
	}
	snap := w.paneSnapshotByID(target)
	if target == "" || snap == nil {
		fmt.Fprintf(out, "\n[rysh] pane not found: %s\n", ref)
		w.failRysh("pane not found: %s", ref)
		return
	}
	if !asJSON && limit == 0 {
		limit = paneTimelineTextLimit
	}
	res := paneTimeline(*snap, timeline.Daemon, since, int(limit))
	if shareID, _ := parseMirrorPaneID(target); shareID != "" {
		// A remote pane's timeline is read in its own session; the command
		// runs on the workspace's goroutine, which must not wait on a network
		// round trip. The web door (pane_timeline) asks the remote.
		res.Note = "a remote pane: run ##pane timeline in its own session, or read it through the web door"
	}
	if asJSON {
		b, _ := json.Marshal(res)
		out.Write(append(b, '\n'))
		return
	}
	o := ryshWriter(out)
	head := fmt.Sprintf("timeline of pane %s (%d events, source %s)", shortID(target), len(res.Events), res.Source)
	if res.Note != "" {
		head += " — " + res.Note
	}
	o.Header(head)
	for _, e := range res.Events {
		o.Row("%s", timelineLine(e))
	}
}

// timelineLine is one event as a line: time, agent, kind, then what.
func timelineLine(e timeline.Event) string {
	what := e.Summary
	switch e.Kind {
	case timeline.KindToolCall, timeline.KindToolResult:
		what = strings.TrimSpace(e.Tool + "  " + e.Summary)
		if e.Error {
			what += "  (error)"
		}
	case timeline.KindApproval:
		what = strings.TrimSpace(e.Decision + " by " + e.By + "  " + e.Tool + "  " + e.Summary)
	case timeline.KindAttention:
		what = strings.TrimSpace(e.Decision + "  " + e.Summary)
	}
	return fmt.Sprintf("%s  %-8s %-14s %s", time.UnixMilli(e.At).Format("15:04:05"), e.Agent, e.Kind, what)
}

func parseNonNegative(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("not a non-negative number: %q", s)
	}
	return n, nil
}

// Web door bounds: a client that names no limit gets the newest
// paneTimelineWebDefault events, and never more than paneTimelineWebMax.
const (
	paneTimelineWebDefault = 500
	paneTimelineWebMax     = 2000
)

// Timeline watch (timeline_changed): a pane a web client read is watched for
// timelineWatchLease, checked every timelineWatchEvery.
const (
	timelineWatchLease = 15 * time.Minute
	timelineWatchEvery = 2 * time.Second
)

// timelineWatch is the daemon's one timeline watcher, made when a web server
// is first wired; nil until then (every use is nil-safe).
var timelineWatch struct {
	once sync.Once
	mu   sync.Mutex
	w    *timeline.Watcher
}

// timelineWatcher makes (once) and returns the daemon's watcher: it polls
// leased panes over the bus, hears the daemon's own events, and runs for the
// daemon's life.
func timelineWatcher(pub *msg.NATSPublisher) *timeline.Watcher {
	timelineWatch.once.Do(func() {
		w := timeline.NewWatcher(func(pane string) (string, bool) {
			snap, ok := findWorkspacePane(pub, pane)
			if !ok {
				return "", false
			}
			return timelineFingerprint(snap), true
		}, timelineWatchLease)
		timeline.Daemon.SetOnAdd(w.Touch)
		timelineWatch.mu.Lock()
		timelineWatch.w = w
		timelineWatch.mu.Unlock()
		go w.Run(context.Background(), timelineWatchEvery)
	})
	timelineWatch.mu.Lock()
	defer timelineWatch.mu.Unlock()
	return timelineWatch.w
}

// timelineWatchTouch marks a pane changed if a client watches it.
func timelineWatchTouch(pane string) {
	timelineWatch.mu.Lock()
	w := timelineWatch.w
	timelineWatch.mu.Unlock()
	w.Touch(pane)
}

// timelineFingerprint is what the watcher compares for a pane: its claude
// session and that session's files. A remote (Boat) pane has none here: its
// screen frames touch it instead.
func timelineFingerprint(snap domain.PaneSnapshot) string {
	if shareID, _ := parseMirrorPaneID(snap.ID); shareID != "" {
		return ""
	}
	sid := strings.TrimSpace(snap.Meta[metaClaudeSessionID])
	if !canonicalUUID(sid) {
		return ""
	}
	return sid + ":" + timeline.SessionFingerprint(claudeTranscriptPath(sid))
}

// webTimeline is the closure injected into the web server (SetTimeline). It
// runs on the web server's goroutines and finds the pane over the bus. Every
// answered read leases the pane on watch (nil: no watch).
func webTimeline(pub *msg.NATSPublisher, watch *timeline.Watcher) func(data json.RawMessage) (any, string, string) {
	return func(data json.RawMessage) (any, string, string) {
		var p struct {
			PaneID string `json:"pane_id"`
			Since  int64  `json:"since"`
			Limit  int    `json:"limit"`
		}
		if json.Unmarshal(data, &p) != nil || strings.TrimSpace(p.PaneID) == "" {
			return nil, "bad_request", "pane_id is required"
		}
		if p.Since < 0 || p.Limit < 0 {
			return nil, "bad_request", "since and limit are non-negative"
		}
		if p.Limit == 0 {
			p.Limit = paneTimelineWebDefault
		}
		if p.Limit > paneTimelineWebMax {
			p.Limit = paneTimelineWebMax
		}
		snap, ok := findWorkspacePane(pub, p.PaneID)
		if !ok {
			return nil, "pane_gone", "no such pane"
		}
		watch.Lease(snap.ID)
		if shareID, _ := parseMirrorPaneID(snap.ID); shareID != "" {
			return remotePaneTimeline(context.Background(), snap, p.Since, p.Limit)
		}
		return paneTimeline(snap, timeline.Daemon, p.Since, p.Limit), "", ""
	}
}
