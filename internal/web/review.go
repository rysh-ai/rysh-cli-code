// SPDX-License-Identifier: Apache-2.0

package web

// Diff review (five-sprint plan rows G3a, G3b): the desktop panel's reads
// (diff_files, diff_file, comment_list) and writes (comment_add,
// comment_state, comment_delete, review_send), answered on the existing
// socket with the client's request_id echoed, like clipboard_copy — no new
// HTTP route, so no new auth path. The implementation lives in the actors
// package (actors/review.go) and is injected with SetReview; this side only
// routes. comments_changed and diff_changed tell clients to refetch, never
// carrying a comment or a diff.

import (
	"encoding/json"
	"time"
)

// reviewWrites are the review actions that change state: a comment, a turn
// sent to the agent, or a commit/push/PR with the owner's token. In the
// read-only viewer mode (control off) they are refused, like pairing_approve;
// reads and review_plan stay open (G3B-1, security-lead ledger 375).
var reviewWrites = map[string]bool{
	"comment_add": true, "comment_state": true, "comment_delete": true,
	"review_send": true, "review_approve": true,
	"conflict_send": true, "merge_approve": true, "ci_send": true,
}

// reviewActions are the commands routed to handleReview (handleClientCommand
// lists the same names as case labels, which the WS protocol golden test reads).
var reviewActions = map[string]bool{
	"diff_files": true, "diff_file": true, "comment_list": true, "comment_add": true, "comment_state": true,
	"comment_delete": true, "review_send": true, "review_approve": true, "review_plan": true,
	// SC-C2
	"pr_status": true, "pr_conflicts": true, "conflict_send": true,
	"merge_plan": true, "merge_approve": true, "merge_records": true,
	// CI-LOOP
	"ci_send": true,
}

// ownerDoorOnly are the writes a client may send only through the owner's
// own app door (SC-C2 G3-2, security-lead ledger 438): a merge is a human
// act, never one a shared-door, tunnelled or relayed client asks for. The one
// other door is the session owner's own fresh login (reviewDoorGate).
var ownerDoorOnly = map[string]bool{"merge_approve": true}

// reviewDoorGate refuses an ownerDoorOnly write from any client but the app
// on its private door, except from a client whose login was issued to the
// session owner (the web login's own username) within remoteTaskLoginMaxAge:
// the phone (C5-REMOTE, the Q1 conditions of ledger 484, as task new and
// archive). The merge itself still passes the C2 gate (the merge_plan it
// approves) exactly as from the app. It returns the refusal code and message,
// or "" when the write may go ahead.
func reviewDoorGate(ownerDoor bool, login jwtClaims, owner string, now time.Time) (code, message string) {
	switch {
	case ownerDoor:
		return "", ""
	case login.Sub == "":
		return "owner_door_only", "a merge is approved only from the rysh app on this machine or the session owner's own login"
	case owner == "" || login.Sub != owner:
		return "not_session_owner", "a merge is approved only by the session owner's own login"
	case now.Sub(time.Unix(login.Iat, 0)) > remoteTaskLoginMaxAge:
		return "stale_login", "sign in again to approve a merge from here (the login is older than 12 hours)"
	}
	return "", ""
}

// stampReviewDoor sets the door an ownerDoorOnly write came through, and the
// login behind it, in its params: the implementation records them (and audits
// a remote merge, ledger 504 M-1). Any door or login the client sent itself is
// replaced, never trusted.
func stampReviewDoor(data json.RawMessage, ownerDoor bool, login string) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(data, &m) != nil || m == nil {
		m = map[string]json.RawMessage{}
	}
	delete(m, "door")
	delete(m, "login")
	if ownerDoor {
		m["door"] = json.RawMessage(`"app"`)
	} else {
		m["door"] = json.RawMessage(`"login"`)
		if b, err := json.Marshal(login); err == nil {
			m["login"] = b
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return data
	}
	return out
}

// reviewMaxInFlight caps one client's review requests in flight: each runs
// git on its own goroutine, so a client must not pile them up (second-reader
// review 5). Over the cap the request is answered "busy" at once.
const reviewMaxInFlight = 4

func (s *Server) reviewAcquire(c *wsClient) bool {
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	if s.reviewLoad == nil {
		s.reviewLoad = map[*wsClient]int{}
	}
	if s.reviewLoad[c] >= reviewMaxInFlight {
		return false
	}
	s.reviewLoad[c]++
	return true
}

func (s *Server) reviewRelease(c *wsClient) {
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	if s.reviewLoad[c]--; s.reviewLoad[c] <= 0 {
		delete(s.reviewLoad, c)
	}
}

// SetReview injects the review implementation. Call before Start.
func (s *Server) SetReview(fn func(op string, data json.RawMessage) (any, string, string)) {
	s.review = fn
}

// handleReview answers one review read, to the requesting client only, off the
// readPump goroutine: a diff of a large worktree must not stall the client's
// inbound command stream.
func (s *Server) handleReview(c *wsClient, action string, data json.RawMessage) {
	var head struct {
		RequestID string `json:"request_id"`
		PaneID    string `json:"pane_id"`
		Path      string `json:"path"`
	}
	if json.Unmarshal(data, &head) != nil || head.RequestID == "" {
		return // unanswerable, as with clipboard_copy
	}
	if reviewWrites[action] && !s.ControlEnabled() {
		s.logger.Warn("web: review write rejected — control mode disabled", "action", action)
		reply := map[string]any{"request_id": head.RequestID, "pane_id": head.PaneID,
			"error": "read_only", "message": "review changes need control mode; this view is read-only"}
		if out, err := json.Marshal(map[string]any{"type": action, "data": reply}); err == nil {
			c.trySend(out)
		}
		return
	}
	if ownerDoorOnly[action] {
		if code, message := reviewDoorGate(c.ownerDoor, c.login, s.LoginUsername(), time.Now()); code != "" {
			s.logger.Warn("web: review write rejected — not the owner's door or fresh login", "action", action, "error", code)
			reply := map[string]any{"request_id": head.RequestID, "pane_id": head.PaneID, "error": code, "message": message}
			if out, err := json.Marshal(map[string]any{"type": action, "data": reply}); err == nil {
				c.trySend(out)
			}
			return
		}
		data = stampReviewDoor(data, c.ownerDoor, c.login.Sub)
	}
	fn := s.review
	if !s.reviewAcquire(c) {
		reply := map[string]any{"request_id": head.RequestID, "pane_id": head.PaneID,
			"error": "busy", "message": "too many review requests in flight; retry when one answers"}
		if out, err := json.Marshal(map[string]any{"type": action, "data": reply}); err == nil {
			c.trySend(out)
		}
		return
	}
	go func() {
		defer s.reviewRelease(c)
		reply := map[string]any{"request_id": head.RequestID, "pane_id": head.PaneID}
		if head.Path != "" {
			reply["path"] = head.Path
		}
		if fn == nil {
			reply["error"], reply["message"] = "disabled", "diff review is not available"
		} else if res, code, message := fn(action, data); code != "" {
			reply["error"], reply["message"] = code, message
		} else {
			mergeReviewResult(reply, action, res)
		}
		out, err := json.Marshal(map[string]any{"type": action, "data": reply})
		if err != nil {
			return
		}
		c.trySend(out) // dropped if the client is too slow or gone
	}()
}

// mergeReviewResult puts a result's fields beside request_id: an object's
// fields as they are, a list (comment_list) under "comments".
func mergeReviewResult(reply map[string]any, action string, res any) {
	raw, err := json.Marshal(res)
	if err != nil {
		reply["error"], reply["message"] = "error", err.Error()
		return
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) == nil && obj != nil {
		for k, v := range obj {
			if _, taken := reply[k]; !taken {
				reply[k] = v
			}
		}
		return
	}
	var list []any
	if json.Unmarshal(raw, &list) == nil {
		if list == nil {
			list = []any{}
		}
		reply["comments"] = list
	}
}

// NotifyCommentsChanged tells every client that a pane's comments changed, so
// a panel showing it refetches. The event carries the pane id only.
func (s *Server) NotifyCommentsChanged(paneID string) {
	out, err := json.Marshal(map[string]any{"type": "comments_changed", "data": map[string]any{"pane_id": paneID}})
	if err != nil || s.hub == nil {
		return
	}
	s.hub.sendAll(out)
}

// NotifyPRChanged tells every client that a pane's pull request, its checks
// or its mergeability changed (SC-C2), so a panel showing it refetches
// pr_status. The event carries the pane id only.
func (s *Server) NotifyPRChanged(paneID string) {
	out, err := json.Marshal(map[string]any{"type": "pr_changed", "data": map[string]any{"pane_id": paneID}})
	if err != nil || s.hub == nil {
		return
	}
	s.hub.sendAll(out)
}

// NotifyDiffChanged tells every client that a watched pane's worktree changed
// (debounced by the watcher), so a panel showing it refetches diff_files. The
// event carries the pane id only, never the diff.
func (s *Server) NotifyDiffChanged(paneID string) {
	out, err := json.Marshal(map[string]any{"type": "diff_changed", "data": map[string]any{"pane_id": paneID}})
	if err != nil || s.hub == nil {
		return
	}
	s.hub.sendAll(out)
}
