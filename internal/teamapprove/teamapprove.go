// SPDX-License-Identifier: Apache-2.0

// Package teamapprove is the daemon half of team approvals (T1b, contract
// out/cli-core-t1b-contract.md; security-lead ledger 370): which local
// approval requests go to the workspace's team on rysh-server, exactly what is
// sent, and how a remote answer reaches the local gate. The local gate still
// decides: a remote answer is one more responder, the first answer wins, and a
// timeout is a deny as before.
package teamapprove

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// Share is how a pane is shared upstream.
type Share int

const (
	ShareNone Share = iota
	ShareView
	ShareControl
)

// Policy is what decides whether a request goes upstream.
type Policy struct {
	// Trusted: the workspace's config is trusted on this machine (WT-3): this
	// sends data upstream with no command typed (ledger 368).
	Trusted bool
	// Team: the server says the workspace is a Team workspace.
	Team bool
	// OptIn: the trusted config sets approvals.team: true.
	OptIn bool
	Share Share
	// Push: notify.needs_you.push: rysh (the user chose phone push, PWA C1).
	// With Trusted it sends the user's own held calls to the self route when
	// the team rule does not (SC-C5b A1).
	Push bool
	// RemoteApprove: notify.needs_you.approve: phone. Without it a self
	// record can only be denied from rysh.ai (C5-1, ledger 437).
	RemoteApprove bool
	// Together (SHARED-PANES TG-1) is the trusted config's approvals.together.
	Together bool
	// ShareID is the pane's active control share ("" without one).
	ShareID string
}

const (
	// MaxSummary bounds the one line sent (bytes, cut on a rune boundary).
	MaxSummary = 512
	// MaxOpen bounds this daemon's open upstream requests (T1-3); further
	// approvals stay local only.
	MaxOpen = 20
)

// ShouldSend: trusted, Team, and either a control-mode share (members can
// already type there) or the opt-in (T1-2).
func ShouldSend(p Policy) bool {
	return p.Trusted && p.Team && (p.Share == ShareControl || p.OptIn)
}

// SendSelf: trusted and phone push on (C5-1). Used only when ShouldSend
// does not hold; the team record wins.
// SendTogether is SHARED-PANES TG-2: a trusted approvals.together on a pane in
// an active control share.
func SendTogether(p Policy) bool {
	return p.Trusted && p.Together && p.Share == ShareControl && p.ShareID != ""
}

func SendSelf(p Policy) bool {
	return p.Trusted && p.Push
}

// Kind is the record's kind, or "" for a request that is not an approve/deny
// decision (ask_user's questions and choices stay at the pane).
func Kind(t msg.ApprovalType) string {
	switch t {
	case msg.ApprovalTypeDiff:
		return "file"
	case msg.ApprovalTypeDestructive:
		return "tool"
	}
	return ""
}

// Summary is the one line the team sees: redacted (the pane's own secret
// redaction), control characters as spaces, at most MaxSummary bytes.
func Summary(desc string, redact func(string) string) string {
	s := redact(desc)
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) <= MaxSummary {
		return s
	}
	cut := MaxSummary
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// Request is the record POSTed upstream: exactly these fields (contract).
type Request struct {
	// ShareID (SHARED-PANES TG-8) names the control share of a together request.
	ShareID   string    `json:"share_id,omitempty"`
	RequestID string    `json:"request_id"`
	DaemonID  string    `json:"daemon_id"`
	PaneID    string    `json:"pane_id"`
	PaneName  string    `json:"pane_name"`
	Kind      string    `json:"kind"`
	Summary   string    `json:"summary"`
	ExpiresAt time.Time `json:"expires_at"`
	// RemoteApprove is set on a self record only: whether rysh.ai may
	// approve it (deny always may). A team record never carries it.
	RemoteApprove *bool `json:"remote_approve,omitempty"`
	// Route is set on a team record only (APPROVE-ROUTE): the owners asked
	// first, the risk, the backup group and when it is asked too.
	Route *msg.ApprovalRoute `json:"route,omitempty"`
}

// MarshalJSON writes expires_at as RFC3339 UTC.
func (r Request) MarshalJSON() ([]byte, error) {
	type wire Request
	return json.Marshal(struct {
		wire
		ExpiresAt string `json:"expires_at"`
	}{wire(r), r.ExpiresAt.UTC().Format(time.RFC3339)})
}

// Client posts requests and closes them, with the daemon's upstream key. The
// server stamps who asked from the key; nothing in the body says who.
type Client struct {
	URL, APIKey, WorkspaceID string
	// HTTP is the transport; nil uses a 10 s client. Redirects are never
	// followed, so the key never goes to a host the user did not name.
	HTTP *http.Client
}

func (c Client) http() *http.Client {
	h := c.HTTP
	if h == nil {
		h = &http.Client{Timeout: 10 * time.Second}
	}
	cp := *h
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cp
}

// endpoint is https://<server>/api/workspaces/<ws><suffix>, refusing plain
// http except to a loopback host (tests, a local server).
func (c Client) endpoint(suffix string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(c.URL), "/"))
	if err != nil || u.Host == "" {
		return "", errors.New("team approvals: no upstream server")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Hostname())) {
		return "", fmt.Errorf("team approvals: %s is not https", u.Host)
	}
	if c.WorkspaceID == "" || strings.ContainsAny(c.WorkspaceID, "/?#") {
		return "", errors.New("team approvals: no workspace id")
	}
	return u.String() + "/api/workspaces/" + url.PathEscape(c.WorkspaceID) + suffix, nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (c Client) do(ctx context.Context, suffix string, body any) error {
	if err := localonly.Check("team-approvals"); err != nil {
		return err
	}
	u, err := c.endpoint(suffix)
	if err != nil {
		return err
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	resp, err := c.http().Do(req)
	if err != nil {
		return errors.New("team approvals: could not reach the server")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &StatusError{Code: resp.StatusCode}
	}
	return nil
}

// Post sends one new approval record (once per approval; no retry, T1-3).
func (c Client) Post(ctx context.Context, r Request) error {
	return c.do(ctx, "/approvals", r)
}

// PostSelf sends one approval only the daemon's own member sees and answers
// (SC-C5b A2: its own route, so an older server answers 404 and never turns
// it into a team record).
// PostShare files a together request with the share's subscribers (SHARED-PANES
// TG-8): POST /api/workspaces/:ws/approvals/share.
func (c Client) PostShare(ctx context.Context, r Request) error {
	return c.do(ctx, "/approvals/share", r)
}

func (c Client) PostSelf(ctx context.Context, r Request) error {
	return c.do(ctx, "/approvals/self", r)
}

// Close tells the server a request is answered here or expired.
func (c Client) Close(ctx context.Context, requestID, reason string) error {
	return c.do(ctx, "/approvals/"+url.PathEscape(requestID)+"/close", map[string]string{"reason": reason})
}

// Answer is a remote approver's answer, read from the daemon's own
// server-only subject; ApproverID is stamped by the server (T1-4).
type Answer struct {
	RequestID  string `json:"request_id"`
	Decision   string `json:"decision"`
	ApproverID string `json:"approver_id"`
	// ApproverIDs (SHARED-PANES TG-10) are the users who approved a share row.
	ApproverIDs []string `json:"approver_ids,omitempty"`
}

// Tracker holds this daemon's open upstream requests.
type Tracker struct {
	mu      sync.Mutex
	now     func() time.Time
	open    map[string]time.Time
	expired []string // pruned while still open, for Expired
}

// NewTracker returns an empty tracker; now is the clock (time.Now in use).
func NewTracker(now func() time.Time) *Tracker {
	if now == nil {
		now = time.Now
	}
	return &Tracker{now: now, open: map[string]time.Time{}}
}

// Open records a request as sent upstream, or reports false when the daemon
// already has MaxOpen open (it then stays local only).
func (t *Tracker) Open(id string, expires time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked()
	if len(t.open) >= MaxOpen {
		return false
	}
	t.open[id] = expires
	return true
}

func (t *Tracker) pruneLocked() {
	now := t.now()
	for id, exp := range t.open {
		if !now.Before(exp) {
			delete(t.open, id)
			t.expired = append(t.expired, id)
		}
	}
}

// Answer turns a remote answer into the local gate's response, once, for an
// open request that has not expired. "approve" is a plain yes (a remote
// approver never grants "always"); "deny" is a no; anything else is ignored.
func (t *Tracker) Answer(a Answer) (msg.MsgApprovalResponse, bool) {
	var d msg.ApprovalDecision
	switch a.Decision {
	case "approve":
		d = msg.DecisionYes
	case "deny":
		d = msg.DecisionNo
	default:
		return msg.MsgApprovalResponse{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	exp, ok := t.open[a.RequestID]
	if !ok {
		return msg.MsgApprovalResponse{}, false
	}
	delete(t.open, a.RequestID)
	if !t.now().Before(exp) {
		t.expired = append(t.expired, a.RequestID)
		return msg.MsgApprovalResponse{}, false
	}
	return msg.MsgApprovalResponse{RequestID: a.RequestID, Decision: d}, true
}

// Close removes a request answered locally (or expired) and reports whether
// it was open upstream, so the caller POSTs close only then.
func (t *Tracker) Close(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.open[id]; !ok {
		return false
	}
	delete(t.open, id)
	return true
}

// Expired removes and returns every request whose expiry has passed while it
// was open, so the caller POSTs close for each.
func (t *Tracker) Expired() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked()
	out := t.expired
	t.expired = nil
	return out
}
