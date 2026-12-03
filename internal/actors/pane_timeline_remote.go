// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/remote"
	"github.com/rysh-ai/rysh-cli-code/internal/timeline"
)

// A Boat sandbox pane is a remote-host mirror pane (##boat move attaches it
// with ##remote add): its agent and transcript live in the sandbox. Its
// timeline is read by the sandbox's own daemon and asked over the remote link
// (remote.FrameQuery "timeline"); this side routes and bounds the answer
// again, since it comes from another machine.

// remoteQuerier is what a connected remote host offers the timeline readers
// (*remote.Client).
type remoteQuerier interface {
	Query(ctx context.Context, kind, pane string, params json.RawMessage) (json.RawMessage, error)
}

// remoteQueriers holds each connected remote host's client, by host alias.
var remoteQueriers = struct {
	mu     sync.Mutex
	byHost map[string]remoteQuerier
}{byHost: map[string]remoteQuerier{}}

// remotePaneTimelineTimeout bounds the whole remote read.
const remotePaneTimelineTimeout = 15 * time.Second

func registerRemoteQuerier(host string, q remoteQuerier) {
	remoteQueriers.mu.Lock()
	defer remoteQueriers.mu.Unlock()
	remoteQueriers.byHost[host] = q
}

// unregisterRemoteQuerier removes host's entry only if it is still q, so a
// late drop of an old connection cannot remove its successor.
func unregisterRemoteQuerier(host string, q remoteQuerier) {
	remoteQueriers.mu.Lock()
	defer remoteQueriers.mu.Unlock()
	if remoteQueriers.byHost[host] == q {
		delete(remoteQueriers.byHost, host)
	}
}

// remoteQuerierFor finds the host of a remote-host share id
// (rh.<host>.<tab>): the longest registered alias that prefixes it, since an
// alias may itself contain dots.
func remoteQuerierFor(shareID string) (string, remoteQuerier) {
	remoteQueriers.mu.Lock()
	defer remoteQueriers.mu.Unlock()
	best := ""
	var q remoteQuerier
	for host, hq := range remoteQueriers.byHost {
		if strings.HasPrefix(shareID, remoteHostSharePrefix+host+".") && len(host) > len(best) {
			best, q = host, hq
		}
	}
	return best, q
}

// remotePaneTimeline answers the timeline of a mirror pane. code is "" on
// success, else an error code for the web door.
func remotePaneTimeline(ctx context.Context, snap domain.PaneSnapshot, since int64, limit int) (paneTimelineResult, string, string) {
	shareID, src := parseMirrorPaneID(snap.ID)
	none := paneTimelineResult{Source: timeline.SourceRysh, Events: []timeline.Event{}, Next: since}
	if !strings.HasPrefix(shareID, remoteHostSharePrefix) {
		none.Note = "a shared pane's timeline is not available here"
		return none, "", ""
	}
	host, q := remoteQuerierFor(shareID)
	if q == nil {
		return paneTimelineResult{}, "remote_unavailable", "the pane's remote host is not connected"
	}
	params, _ := json.Marshal(struct {
		Since int64 `json:"since"`
		Limit int   `json:"limit"`
	}{since, limit})
	ctx, cancel := context.WithTimeout(ctx, remotePaneTimelineTimeout)
	defer cancel()
	raw, err := q.Query(ctx, remote.CapTimeline, src, params)
	if errors.Is(err, remote.ErrUnsupported) {
		none.Note, none.Via = "the remote rysh does not serve timelines; upgrade it", host
		return none, "", ""
	}
	if err != nil {
		return paneTimelineResult{}, "remote_error", err.Error()
	}
	var res paneTimelineResult
	if json.Unmarshal(raw, &res) != nil {
		return paneTimelineResult{}, "remote_error", "the remote answered no timeline"
	}
	return boundRemoteTimeline(res, host, limit), "", ""
}

// boundRemoteTimeline re-applies this side's bounds to another machine's
// answer: clean one-line fields, at most limit (or the web maximum) events.
func boundRemoteTimeline(res paneTimelineResult, host string, limit int) paneTimelineResult {
	if limit <= 0 || limit > paneTimelineWebMax {
		limit = paneTimelineWebMax
	}
	if len(res.Events) > limit {
		res.Events = res.Events[len(res.Events)-limit:]
	}
	clean := func(s string) string { return timeline.Summary(s) }
	evs := make([]timeline.Event, 0, len(res.Events))
	for _, e := range res.Events {
		e.ID, e.Kind, e.Source, e.Agent = clean(e.ID), clean(e.Kind), clean(e.Source), clean(e.Agent)
		e.Tool, e.CallID, e.Summary = clean(e.Tool), clean(e.CallID), clean(e.Summary)
		e.Decision, e.By = clean(e.Decision), clean(e.By)
		evs = append(evs, e)
	}
	res.Events = evs
	res.Source, res.Session, res.Note = clean(res.Source), clean(res.Session), clean(res.Note)
	res.Via = host
	return res
}
