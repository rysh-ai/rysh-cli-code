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
	// Notice writes one line into the pane, so an answer from rysh.ai shows
	// where the request was asked (C5-3).
	Notice func(paneID, line string)
	// Log is one structured log line (slog.Info in use).
	Log func(m string, kv ...any)
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	once     sync.Once
	tracker  *Tracker
	mu       sync.Mutex
	panes    map[string]string // request id -> pane id, for open upstream requests
	seen     map[string]bool   // request ids already handled (a re-delivery is not a second POST)
	logged   map[string]bool   // log-once keys
	self     map[string]bool   // open self requests -> may rysh.ai approve (C5-1)
	disabled bool              // the server refused this daemon (403) or has no T1b routes (404)
	selfOff  bool              // the server refused or has no self route; team requests go on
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
	b.forgetLocked(a.RequestID)
	b.mu.Unlock()
	if !known {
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
}

// Local handles a pane.<id>.approval.response: when it answers an open
// upstream request, the server is told it is closed. The echo of a remote
// answer finds nothing open, so it closes nothing.
func (b *Bridge) Local(ctx context.Context, r msg.MsgApprovalResponse) {
	b.init()
	if !b.tracker.Close(r.RequestID) {
		return
	}
	b.mu.Lock()
	b.forgetLocked(r.RequestID)
	b.mu.Unlock()
	b.close(ctx, r.RequestID, "answered")
}

// Sweep closes every upstream request whose gate has timed out (the gate
// denies by itself).
func (b *Bridge) Sweep(ctx context.Context) {
	b.init()
	for _, id := range b.tracker.Expired() {
		b.mu.Lock()
		b.forgetLocked(id)
		b.mu.Unlock()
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

// active is the daemon's running bridge, for OpenApprovalFor (the needs-you
// notifier runs in the same process, outside the workspace actor).
var active atomic.Pointer[Bridge]

// SetActive makes b the daemon's running bridge (nil clears it).
func SetActive(b *Bridge) { active.Store(b) }

// OpenApprovalFor is OpenFor on the running bridge ("" without one).
func OpenApprovalFor(pane string) string { return active.Load().OpenFor(pane) }

// ApprovalWaiting is Waiting on the running bridge (false without one).
func ApprovalWaiting(pane, requestID string) bool { return active.Load().Waiting(pane, requestID) }
