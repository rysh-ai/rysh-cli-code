// SPDX-License-Identifier: Apache-2.0

package teamapprove

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// GateTimeout is the local gate's own wait (rysh-shared agentic
// waitForApproval: 5 minutes, then a deny). A record's expires_at is this far
// from when the daemon saw the request.
const GateTimeout = 5 * time.Minute

// mintedID is TC's server-minted daemon id shape; the session-name fallback
// never matches it, so a daemon without a minted id sends nothing.
var mintedID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// workspaceToken is one NATS token: no dot, no wildcard, no space.
var workspaceToken = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// AnswerSubject is the daemon's own server-only answer subject,
// ws.<ws>.approvals.answer.<daemon_id>, or false when either part is not a
// single literal token (never a wildcard; contract step 4, T1-1).
func AnswerSubject(workspace, daemonID string) (string, bool) {
	if !workspaceToken.MatchString(workspace) || !mintedID.MatchString(daemonID) {
		return "", false
	}
	return "ws." + workspace + ".approvals.answer." + daemonID, true
}

// StatusError is a non-2xx answer from the server.
type StatusError struct{ Code int }

func (e *StatusError) Error() string {
	return "team approvals: the server answered " + http.StatusText(e.Code)
}

func statusIs(err error, code int) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Code == code
}

// API is what the bridge needs from the server (Client in use).
type API interface {
	Post(ctx context.Context, r Request) error
	PostSelf(ctx context.Context, r Request) error
	PostShare(ctx context.Context, r Request) error
	Close(ctx context.Context, requestID, reason string) error
}

// Bridge sends this daemon's approval requests upstream and hands remote
// answers to the local gate. Every method is safe from any goroutine; none
// holds a lock across a call to the server. The local gate is never waited
// on or changed: everything here is best effort (contract test 7).
type Bridge struct {
	API API
	// DaemonID is TC's server-minted id; anything else sends nothing.
	DaemonID string
	// Policy is the send policy for a pane, read at the moment of the request.
	Policy func(paneID string) Policy
	// PaneName is the pane's given name.
	PaneName func(paneID string) string
	// Redact is the pane's own secret redaction (secret NAT).
	Redact func(string) string
	// Respond publishes a remote answer to the pane's local gate.
	Respond func(paneID string, r msg.MsgApprovalResponse)
	// Deliver hands a together request's server answer to the gate in process
	// (rysh-shared agentic RemoteApprovals.Deliver; A1 S-2): never a bus subject.
	Deliver func(paneID, requestID string, approverIDs []string, decision string) bool
	// Held says a together request is held after the local yes (on), until
	// the gate's timeout, or no longer (SHARED-PANES A3): for the app's share
	// header only. Nil is off.
	Held func(paneID, requestID string, until time.Time, on bool)
	// Notice writes one line into the pane, so an answer from rysh.ai shows
	// where the request was asked (C5-3).
	Notice func(paneID, line string)
	// Route is where a team request goes first (APPROVE-ROUTE); nil or a nil
	// result: the team.
	Route func(paneID string, r msg.MsgApprovalRequest) *msg.ApprovalRoute
	// Log is one structured log line (slog.Info in use).
	Log func(m string, kv ...any)
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	once     sync.Once
	tracker  *Tracker
	mu       sync.Mutex
	panes    map[string]string    // request id -> pane id, for open upstream requests
	seen     map[string]bool      // request ids already handled (a re-delivery is not a second POST)
	logged   map[string]bool      // log-once keys
	self     map[string]bool      // open self requests -> may rysh.ai approve (C5-1)
	share    map[string]bool      // open together requests (SHARED-PANES): answers go by Deliver
	until    map[string]time.Time // open together requests -> the gate's timeout (A3 Held)
	disabled bool                 // the server refused this daemon (403) or has no T1b routes (404)
	selfOff  bool                 // the server refused or has no self route; team requests go on
}

func (b *Bridge) init() {
	b.once.Do(func() {
		now := b.Now
		if now == nil {
			now = time.Now
		}
		b.Now = now
		b.tracker = NewTracker(now)
		b.panes = map[string]string{}
		b.seen = map[string]bool{}
		b.logged = map[string]bool{}
		b.self = map[string]bool{}
		b.share = map[string]bool{}
		b.until = map[string]time.Time{}
	})
}

func (b *Bridge) logOnce(key, m string, kv ...any) {
	b.mu.Lock()
	first := !b.logged[key]
	b.logged[key] = true
	b.mu.Unlock()
	if first && b.Log != nil {
		b.Log(m, kv...)
	}
}

// Request handles a local pane.<id>.approval.request: one POST when the
// policy allows it (the team record when the team rule holds, else the
// user's own self record), else nothing.
func (b *Bridge) Request(ctx context.Context, paneID string, r msg.MsgApprovalRequest) {
	b.init()
	if r.Together {
		b.requestTogether(ctx, paneID, r)
		return
	}
	kind := Kind(r.Type)
	if kind == "" || r.RequestID == "" || !mintedID.MatchString(b.DaemonID) || b.Policy == nil {
		return
	}
	pol := b.Policy(paneID)
	team := ShouldSend(pol)
	self := !team && SendSelf(pol)
	if !team && !self {
		return
	}
	b.mu.Lock()
	if b.disabled || (self && b.selfOff) || b.seen[r.RequestID] {
		b.mu.Unlock()
		return
	}
	b.seen[r.RequestID] = true
	b.mu.Unlock()

	exp := b.Now().Add(GateTimeout)
	if !b.tracker.Open(r.RequestID, exp) {
		b.logOnce("cap", "team approvals: this daemon has the most open upstream requests; further approvals stay local at the pane", "max_open", MaxOpen)
		return
	}
	b.mu.Lock()
	b.panes[r.RequestID] = paneID
	if self {
		b.self[r.RequestID] = pol.RemoteApprove
	}
	b.mu.Unlock()

	name := paneID
	if b.PaneName != nil {
		name = b.PaneName(paneID)
	}
	redact := b.Redact
	if redact == nil {
		redact = func(string) string { return "" } // no redaction known: send no summary
	}
	rec := Request{
		RequestID: r.RequestID, DaemonID: b.DaemonID, PaneID: paneID, PaneName: name,
		Kind: kind, Summary: Summary(r.Description, redact), ExpiresAt: exp,
	}
	var err error
	if self {
		allow := pol.RemoteApprove
		rec.RemoteApprove = &allow
		err = b.API.PostSelf(ctx, rec)
	} else {
		if b.Route != nil {
			rec.Route = b.Route(paneID, r)
		}
		err = b.API.Post(ctx, rec)
	}
	if err == nil {
		return
	}
	// Not upstream after all: forget it, so nothing is closed for it later.
	b.tracker.Close(r.RequestID)
	refused := statusIs(err, http.StatusForbidden) || statusIs(err, http.StatusNotFound)
	b.mu.Lock()
	b.forgetLocked(r.RequestID)
	switch {
	case refused && self:
		b.selfOff = true // an older server: no self route; team requests go on
	case refused:
		b.disabled = true
	}
	b.mu.Unlock()
	if refused && self {
		b.logOnce("self", "team approvals: the server has no approvals for your own phone (an older version, or refused); they stay local at the pane")
		return
	}
	switch {
	case statusIs(err, http.StatusForbidden):
		b.logOnce("403", "team approvals: the server refused this daemon; approvals stay local at the pane")
	case statusIs(err, http.StatusNotFound):
		b.logOnce("404", "team approvals: the server has no team approvals (an older version); approvals stay local at the pane")
	case statusIs(err, http.StatusTooManyRequests):
		b.logOnce("429", "team approvals: the server's limit for open approvals is reached; this one stays local at the pane")
	default:
		b.logOnce("post", "team approvals: could not send upstream; approvals stay local at the pane", "err", err)
	}
}

// requestTogether files a together request with the share's subscribers. The
// gate holds it for a second answer, so any failure to ask is a deny at once
// (TG-2): never a request left to stand on one yes until its timeout.
func (b *Bridge) requestTogether(ctx context.Context, paneID string, r msg.MsgApprovalRequest) {
	deny := func(why string) {
		b.logOnce("together-"+why, "team approvals: a together approval could not reach the second person; it is denied", "why", why)
		if b.Respond != nil {
			b.Respond(paneID, msg.MsgApprovalResponse{RequestID: r.RequestID, Decision: msg.DecisionNo,
				Reason: "approve together: the second person could not be asked (" + why + ")"})
		}
	}
	if r.RequestID == "" {
		return
	}
	b.mu.Lock()
	seen := b.seen[r.RequestID]
	b.seen[r.RequestID] = true
	b.mu.Unlock()
	if seen {
		return
	}
	kind := Kind(r.Type)
	var pol Policy
	if b.Policy != nil {
		pol = b.Policy(paneID)
	}
	switch {
	case kind == "":
		deny("kind")
		return
	case !mintedID.MatchString(b.DaemonID):
		deny("daemon id")
		return
	case !SendTogether(pol):
		deny("not a together share")
		return
	}
	exp := b.Now().Add(GateTimeout)
	if !b.tracker.Open(r.RequestID, exp) {
		deny("cap")
		return
	}
	b.mu.Lock()
	b.panes[r.RequestID] = paneID
	b.share[r.RequestID] = true
	b.until[r.RequestID] = exp
	b.mu.Unlock()
	name := paneID
	if b.PaneName != nil {
		name = b.PaneName(paneID)
	}
	redact := b.Redact
	if redact == nil {
		redact = func(string) string { return "" } // no redaction known: send no summary
	}
	err := b.API.PostShare(ctx, Request{
		ShareID: pol.ShareID, RequestID: r.RequestID, DaemonID: b.DaemonID, PaneID: paneID, PaneName: name,
		Kind: kind, Summary: Summary(r.Description, redact), ExpiresAt: exp,
	})
	if err == nil {
		return
	}
	b.tracker.Close(r.RequestID)
	b.mu.Lock()
	b.forgetLocked(r.RequestID)
	b.mu.Unlock()
	switch {
	case statusIs(err, http.StatusBadRequest), statusIs(err, http.StatusForbidden), statusIs(err, http.StatusNotFound):
		deny("refused")
	default:
		deny("unreachable")
	}
}

// Remote handles one message on the daemon's own answer subject. An answer
// counts once, for an open, unexpired request; it goes to the local gate,
// which still takes the first answer it gets.
func (b *Bridge) Remote(data []byte) {
	b.init()
	var a Answer
	if json.Unmarshal(data, &a) != nil {
		return
	}
	b.mu.Lock()
	allow, isSelf := b.self[a.RequestID]
	b.mu.Unlock()
	if isSelf && !allow && a.Decision == "approve" {
		// C5-1: approve from rysh.ai is off; the request stays open at the pane.
		b.logOnce("self-approve", "team approvals: an approve from rysh.ai was ignored; set notify.needs_you.approve: phone to allow it (deny always works)")
		return
	}
	resp, ok := b.tracker.Answer(a)
	if !ok {
		return
	}
	b.mu.Lock()
	pane, known := b.panes[a.RequestID]
	isShare := b.share[a.RequestID]
	b.forgetLocked(a.RequestID)
	b.mu.Unlock()
	if !known {
		return
	}
	if isShare {
		// A1 S-2: the second answer of a together request goes to the gate in
		// process, never on approval.response.
		if b.Deliver != nil {
			b.Deliver(pane, a.RequestID, a.ApproverIDs, a.Decision)
		}
		b.held(pane, a.RequestID, time.Time{}, false)
		if b.Log != nil {
			b.Log("team approvals: answered on the share", "request_id", a.RequestID, "pane_id", pane, "decision", a.Decision, "approver_ids", a.ApproverIDs)
		}
		if b.Notice != nil {
			word := "denied"
			if a.Decision == "approve" {
				word = "approved"
			}
			b.Notice(pane, "["+word+" on rysh.ai by a watcher]")
		}
		return
	}
	if b.Log != nil {
		// T1-4: the approver's id, never a name.
		b.Log("team approvals: answered upstream", "request_id", a.RequestID, "pane_id", pane, "decision", a.Decision, "approver_id", a.ApproverID)
	}
	if b.Respond != nil {
		b.Respond(pane, resp)
	}
	if b.Notice != nil {
		word := "denied"
		if resp.Decision == msg.DecisionYes {
			word = "approved"
		}
		b.Notice(pane, "["+word+" on rysh.ai]")
	}
}

// forgetLocked drops an open request's pane and self entries (b.mu held).
func (b *Bridge) forgetLocked(id string) {
	delete(b.panes, id)
	delete(b.self, id)
	delete(b.share, id)
	delete(b.until, id)
}

// held calls the Held hook, if any (A3).
func (b *Bridge) held(pane, id string, until time.Time, on bool) {
	if b.Held != nil && pane != "" {
		b.Held(pane, id, until, on)
	}
}

// Local handles a pane.<id>.approval.response: when it answers an open
// upstream request, the server is told it is closed. The echo of a remote
// answer finds nothing open, so it closes nothing.
func (b *Bridge) Local(ctx context.Context, r msg.MsgApprovalResponse) {
	b.init()
	b.mu.Lock()
	isShare := b.share[r.RequestID]
	pane, until := b.panes[r.RequestID], b.until[r.RequestID]
	b.mu.Unlock()
	if isShare && (r.Decision == msg.DecisionYes || r.Decision == msg.DecisionYesAlways) {
		b.held(pane, r.RequestID, until, true)
		return // the watcher still answers the share row
	}
	if !b.tracker.Close(r.RequestID) {
		return
	}
	b.mu.Lock()
	b.forgetLocked(r.RequestID)
	b.mu.Unlock()
	if isShare {
		b.held(pane, r.RequestID, time.Time{}, false)
	}
	b.close(ctx, r.RequestID, "answered")
}

// Sweep closes every upstream request whose gate has timed out (the gate
// denies by itself).
func (b *Bridge) Sweep(ctx context.Context) {
	b.init()
	for _, id := range b.tracker.Expired() {
		b.mu.Lock()
		pane, isShare := b.panes[id], b.share[id]
		b.forgetLocked(id)
		b.mu.Unlock()
		if isShare {
			b.held(pane, id, time.Time{}, false)
		}
		b.close(ctx, id, "expired")
	}
}

func (b *Bridge) close(ctx context.Context, id, reason string) {
	err := b.API.Close(ctx, id, reason)
	if err == nil || statusIs(err, http.StatusConflict) {
		return // 409 approval_closed: already closed on the server
	}
	b.logOnce("close", "team approvals: could not close an upstream request", "err", err)
}

// OpenFor is the id of a request pane waits on upstream ("" when none): the
// smallest id, so the answer is stable when there are several.
func (b *Bridge) OpenFor(pane string) string {
	if b == nil {
		return ""
	}
	b.init()
	b.mu.Lock()
	defer b.mu.Unlock()
	best := ""
	for id, p := range b.panes {
		if p == pane && (best == "" || id < best) {
			best = id
		}
	}
	return best
}

// Waiting reports whether requestID is pane's own open upstream request (the
// SC-C5b pane view answers only then).
func (b *Bridge) Waiting(pane, requestID string) bool {
	if b == nil || requestID == "" {
		return false
	}
	b.init()
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.panes[requestID]
	return ok && p == pane
}

// Together is the together check of pane at this moment (TG-1/TG-2), for the
// gate's SetApprovalTogether.
func (b *Bridge) Together(pane string) bool {
	return b != nil && b.Policy != nil && SendTogether(b.Policy(pane))
}

// active is the daemon's running bridge, for OpenApprovalFor (the needs-you
// notifier runs in the same process, outside the workspace actor).
var active atomic.Pointer[Bridge]

// SetActive makes b the daemon's running bridge (nil clears it).
func SetActive(b *Bridge) { active.Store(b) }

// OpenApprovalFor is OpenFor on the running bridge ("" without one).
func OpenApprovalFor(pane string) string { return active.Load().OpenFor(pane) }

// TogetherFor is Together on the running bridge (false without one).
func TogetherFor(pane string) bool { return active.Load().Together(pane) }

// ApprovalWaiting is Waiting on the running bridge (false without one).
func ApprovalWaiting(pane, requestID string) bool { return active.Load().Waiting(pane, requestID) }
