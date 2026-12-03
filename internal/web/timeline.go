// SPDX-License-Identifier: Apache-2.0

package web

// Per-pane timeline (five-sprint plan row TL, daemon half): pane_timeline is
// a read answered on the existing socket to the asking client only, with its
// request_id echoed, like the review reads — no new HTTP route, so no new
// auth path. It changes nothing, so it is served with control mode off too.
// The implementation (actors/pane_timeline.go) is injected with SetTimeline;
// this side only routes.

import "encoding/json"

// SetTimeline injects the timeline implementation. Call before Start.
func (s *Server) SetTimeline(fn func(data json.RawMessage) (any, string, string)) {
	s.timeline = fn
}

// NotifyTimelineChanged tells every client that a watched pane's timeline
// changed, so a client showing it fetches again. The event carries the pane id
// only, never an event.
func (s *Server) NotifyTimelineChanged(paneID string) {
	out, err := json.Marshal(map[string]any{"type": "timeline_changed", "data": map[string]any{"pane_id": paneID}})
	if err != nil || s.hub == nil {
		return
	}
	s.hub.sendAll(out)
}

// handleTimeline answers one pane_timeline, off the readPump goroutine (a
// transcript tail is read from disk). It shares the review reads' per-client
// in-flight cap.
func (s *Server) handleTimeline(c *wsClient, data json.RawMessage) {
	const action = "pane_timeline"
	var head struct {
		RequestID string `json:"request_id"`
		PaneID    string `json:"pane_id"`
		Since     int64  `json:"since"` // read by the implementation
		Limit     int    `json:"limit"` // read by the implementation
	}
	if json.Unmarshal(data, &head) != nil || head.RequestID == "" {
		return // unanswerable, as with clipboard_copy
	}
	send := func(reply map[string]any) {
		if out, err := json.Marshal(map[string]any{"type": action, "data": reply}); err == nil {
			c.trySend(out) // dropped if the client is too slow or gone
		}
	}
	if !s.reviewAcquire(c) {
		send(map[string]any{"request_id": head.RequestID, "pane_id": head.PaneID,
			"error": "busy", "message": "too many requests in flight; retry when one answers"})
		return
	}
	fn := s.timeline
	go func() {
		defer s.reviewRelease(c)
		reply := map[string]any{"request_id": head.RequestID, "pane_id": head.PaneID}
		if fn == nil {
			reply["error"], reply["message"] = "disabled", "the pane timeline is not available"
		} else if res, code, message := fn(data); code != "" {
			reply["error"], reply["message"] = code, message
		} else {
			mergeReviewResult(reply, action, res)
		}
		send(reply)
	}()
}
