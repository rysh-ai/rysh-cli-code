// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// PWA row (0.2.21; rysh-server docs/pwa-push-api.md). C1: a needs-you
// moment also goes to the signed-in user's own phone through rysh.ai (S3).
// The daemon names itself by its server-minted id, which the server binds to
// the calling key; the answer's notify_id names this one wait, and C2 applies
// a reply only against it.

// mintedDaemonID is TC's server-minted id shape (the session-name fallback
// never matches it).
var mintedDaemonID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// MaxReplyText is S4's bound on a reply, in characters.
const MaxReplyText = 500

// ValidReplyText is S4's rule, checked again on the daemon: 1..500
// characters of valid UTF-8, one line, and no control character at all (C0
// including tab, ESC and ^C; DEL; C1). The text is typed into a terminal, so
// an escape sequence or a ^C would be terminal injection.
func ValidReplyText(s string) bool {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > MaxReplyText {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	return true
}

// Waits is each pane's current open wait (its notify_id), shared by the S3
// sink (which opens one) and the reply runner (which takes it). Safe from any
// goroutine.
type Waits struct {
	mu     sync.Mutex
	byPane map[string]string
}

// NewWaits is an empty set of waits.
func NewWaits() *Waits { return &Waits{byPane: map[string]string{}} }

// Open records notifyID as pane's current wait (a newer one replaces it).
func (w *Waits) Open(pane, notifyID string) {
	if w == nil || pane == "" || notifyID == "" {
		return
	}
	w.mu.Lock()
	w.byPane[pane] = notifyID
	w.mu.Unlock()
}

// Current is pane's open wait ("" when none).
func (w *Waits) Current(pane string) string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.byPane[pane]
}

// Take closes pane's wait if it is notifyID, and reports whether it was
// (one reply per wait; an older or a closed wait is never taken).
func (w *Waits) Take(pane, notifyID string) bool {
	if w == nil || notifyID == "" {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.byPane[pane] != notifyID {
		return false
	}
	delete(w.byPane, pane)
	return true
}

// AccountPushSink sends alerts to the key owner's own phone through S3.
type AccountPushSink struct {
	conn     PushConn
	daemonID string
	waits    *Waits
	client   *http.Client
	// noRoute is set once the server answered 404 (no S3 yet): quiet after.
	noRoute atomic.Bool
	// ApprovalFor names the open T1b approval a pane waits on ("" none), so
	// the phone shows the approve buttons for it (API S3 approval_id).
	ApprovalFor func(pane string) string
}

// NewAccountPushSink sends through conn as daemonID (server-minted), opening
// a wait in waits for each needs-you notify the server accepts.
func NewAccountPushSink(conn PushConn, daemonID string, waits *Waits) *AccountPushSink {
	return &AccountPushSink{conn: conn, daemonID: daemonID, waits: waits, client: &http.Client{
		Timeout:       pushTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Name implements Sink.
func (s *AccountPushSink) Name() string { return "account-push" }

// Takes reports whether the sink sends event (eventTaker).
func (s *AccountPushSink) Takes(event string) bool { return event != EventHealth }

type notifyDoc struct {
	Kind       string `json:"kind"`
	PaneID     string `json:"pane_id"`
	DaemonID   string `json:"daemon_id"`
	ApprovalID string `json:"approval_id,omitempty"`
}

type notifyAnswer struct {
	NotifyID string `json:"notify_id"`
	Sent     *int   `json:"sent"`
	Gone     int    `json:"gone"`
	Failed   int    `json:"failed"` // 0.2.21 server; absent (0) before
}

// Deliveries is how many of the user's devices an alert reached (sent),
// were unsubscribed (gone) or failed, as the server answered.
type Deliveries struct{ Sent, Gone, Failed int }

// Send implements Sink.
func (s *AccountPushSink) Send(ctx context.Context, a Alert) error {
	_, err := s.sendCounted(ctx, a)
	if errors.Is(err, errQuiet) {
		return nil
	}
	return err
}

// sendCounted is Send plus the server's device counts (nil when it gave
// none). A 200 that reached no device (sent 0) is an error: no phone got it.
func (s *AccountPushSink) sendCounted(ctx context.Context, a Alert) (*Deliveries, error) {
	// The account route answers needs_you and done only: the daily report's
	// digest goes to the browsers (PushSink) and the other sinks, and a spend
	// alert is not sent as either (SPEND-ALERT; the server part adds a spend kind).
	if e := a.event(); e == EventDigest || e == EventSpend {
		return nil, errQuiet
	}
	// SC-E9 gate here, not in Send: notify test (Probe) calls sendCounted
	// directly, and local-only mode must stop that send too.
	if err := localonly.Check("phone-push"); err != nil {
		return nil, err
	}
	if s.noRoute.Load() {
		return nil, errQuiet
	}
	if !mintedDaemonID.MatchString(s.daemonID) {
		return nil, errors.New("account push: this daemon has no server-minted id yet")
	}
	kind := "needs_you"
	if a.event() == EventDone {
		kind = "done"
	}
	doc := notifyDoc{Kind: kind, PaneID: a.PaneID, DaemonID: s.daemonID}
	if kind == "needs_you" && s.ApprovalFor != nil {
		doc.ApprovalID = s.ApprovalFor(a.PaneID)
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(s.conn.URL, "/") + "/api/workspaces/" + url.PathEscape(s.conn.WorkspaceID) + "/push/web/notify"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.conn.APIKey)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("account push: %s", scrubKey(err.Error(), s.conn.APIKey))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusNotFound {
		s.noRoute.Store(true)
		return nil, errors.New("account push: the server has no push to your rysh.ai account yet (an older version); not sending again")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("account push: the server answered %d", resp.StatusCode)
	}
	var ans notifyAnswer
	_ = json.Unmarshal(raw, &ans)
	var d *Deliveries
	if ans.Sent != nil {
		d = &Deliveries{Sent: *ans.Sent, Gone: ans.Gone, Failed: ans.Failed}
		if d.Sent == 0 {
			return d, fmt.Errorf("account push: no phone took it (sent 0, gone %d, failed %d)", d.Gone, d.Failed)
		}
	}
	if kind != "needs_you" {
		return d, nil
	}
	if ans.NotifyID == "" {
		return d, errors.New("account push: the server gave no notify_id")
	}
	s.waits.Open(a.PaneID, ans.NotifyID)
	return d, nil
}

func scrubKey(s, key string) string {
	if key == "" {
		return s
	}
	return strings.ReplaceAll(s, key, "<key>")
}

// daemonWaits is the process's one set of waits: the needs-you notifier's S3
// sink and the daemon's reply runner run in the same daemon process.
var daemonWaits = NewWaits()

// DaemonWaits is the daemon process's shared waits.
func DaemonWaits() *Waits { return daemonWaits }
