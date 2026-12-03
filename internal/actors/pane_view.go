// SPDX-License-Identifier: Apache-2.0

package actors

// pane_view.go — SC-C5b B1 (design out/surpass-c5-design.md; security-lead
// ledger 437, B accepted as designed): a read-only look at a pane from the
// user's phone, only while that pane waits for them. The server asks on this
// daemon's own literal subject ws.<ws>.pane_view.<daemon_id> (server-only
// PUB, SUB only for the literal minted id) with {pane_id, notify_id} or
// {pane_id, request_id}. The daemon answers only while that wait (needs-you
// push) or that approval (its own upstream request) is open now, with the
// pane's current screen: ANSI and control characters stripped, through the
// pane's secret redaction, at most 60 lines of 200 runes, once a second per
// pane. There is no input path here: nothing is ever typed into the pane.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/gateway"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/needsyou"
	"github.com/rysh-ai/rysh-cli-code/internal/teamapprove"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

const (
	paneViewMaxLines = 60
	paneViewMaxCols  = 200
	// paneViewEvery is the least time between two answers for one pane.
	paneViewEvery = time.Second
	// paneViewScreenTimeout bounds the local screen read (the server waits 2 s).
	paneViewScreenTimeout = 1500 * time.Millisecond
)

// paneViewSubject is ws.<ws>.pane_view.<daemon_id>, or false unless both
// parts are one literal token (never a wildcard; the id server-minted).
func paneViewSubject(workspace, daemonID string) (string, bool) {
	if !replyWorkspace.MatchString(workspace) || !replyDaemonID.MatchString(daemonID) {
		return "", false
	}
	return "ws." + workspace + ".pane_view." + daemonID, true
}

// paneViewReq is what the server asks: one pane and exactly one open wait.
type paneViewReq struct {
	PaneID    string `json:"pane_id"`
	NotifyID  string `json:"notify_id"`
	RequestID string `json:"request_id"`
}

// paneViewAnswer is the reply: the view, or an error code.
type paneViewAnswer struct {
	PaneID  string   `json:"pane_id,omitempty"`
	Lines   []string `json:"lines,omitempty"`
	Waiting bool     `json:"waiting,omitempty"`
	TS      int64    `json:"ts,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// paneViewer decides and builds the answers. Its funcs read state that is
// safe from any goroutine; none of them can write to a pane.
type paneViewer struct {
	waitingNotify   func(pane, notifyID string) bool
	waitingApproval func(pane, requestID string) bool
	screen          func(pane string) ([]string, error)
	redact          func(string) string
	now             func() time.Time

	mu   sync.Mutex
	last map[string]time.Time
}

func (v *paneViewer) answer(data []byte) paneViewAnswer {
	notWaiting := paneViewAnswer{Error: "not_waiting"}
	var req paneViewReq
	if json.Unmarshal(data, &req) != nil || req.PaneID == "" || (req.NotifyID == "") == (req.RequestID == "") {
		return notWaiting
	}
	open := false
	if req.NotifyID != "" {
		open = v.waitingNotify != nil && v.waitingNotify(req.PaneID, req.NotifyID)
	} else {
		open = v.waitingApproval != nil && v.waitingApproval(req.PaneID, req.RequestID)
	}
	if !open {
		return notWaiting
	}
	now := v.now()
	v.mu.Lock()
	if v.last == nil {
		v.last = map[string]time.Time{}
	}
	if t, ok := v.last[req.PaneID]; ok && now.Sub(t) < paneViewEvery {
		v.mu.Unlock()
		return paneViewAnswer{Error: "rate_limited"}
	}
	v.last[req.PaneID] = now
	v.mu.Unlock()

	rows, err := v.screen(req.PaneID)
	if err != nil {
		return notWaiting
	}
	redact := v.redact
	if redact == nil {
		redact = func(string) string { return "" } // no redaction known: show nothing
	}
	return paneViewAnswer{PaneID: req.PaneID, Lines: paneViewLines(rows, redact), Waiting: true, TS: now.UnixMilli()}
}

// paneViewLines is the screen as plain text: escapes and every control
// character removed, redacted, each line at most paneViewMaxCols runes, the
// last paneViewMaxLines lines with trailing blank rows dropped.
func paneViewLines(rows []string, redact func(string) string) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		s := strings.Map(func(c rune) rune {
			if unicode.IsControl(c) {
				return ' '
			}
			return c
		}, stripAnsiEscapes(r))
		s = redact(s)
		if rs := []rune(s); len(rs) > paneViewMaxCols {
			s = string(rs[:paneViewMaxCols])
		}
		out = append(out, strings.TrimRight(s, " "))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	if len(out) > paneViewMaxLines {
		out = out[len(out)-paneViewMaxLines:]
	}
	return out
}

// paneViewRunner holds the subscription that answers view requests.
type paneViewRunner struct {
	sub      *nats.Subscription
	stopOnce sync.Once
}

// startPaneViewRunner subscribes v to this daemon's view subject on up.
func startPaneViewRunner(up *nats.Conn, workspace, daemonID string, v *paneViewer) (*paneViewRunner, error) {
	subject, ok := paneViewSubject(workspace, daemonID)
	if !ok {
		return nil, errors.New("pane views: no literal view subject for this daemon")
	}
	if v.now == nil {
		v.now = time.Now
	}
	sub, err := up.Subscribe(subject, func(m *nats.Msg) {
		if m.Reply == "" {
			return
		}
		b, err := json.Marshal(v.answer(m.Data))
		if err != nil {
			return
		}
		_ = m.Respond(b)
	})
	if err != nil {
		return nil, err
	}
	_ = up.Flush()
	return &paneViewRunner{sub: sub}, nil
}

// Stop drops the subscription.
func (r *paneViewRunner) Stop() {
	if r == nil {
		return
	}
	r.stopOnce.Do(func() {
		if r.sub != nil {
			_ = r.sub.Unsubscribe()
		}
	})
}

// paneViewsStartedMsg hands a started runner to the mailbox, which owns it.
type paneViewsStartedMsg struct {
	runner *paneViewRunner
	conn   *nats.Conn
}

// paneViewScreen reads a pane's current screen over the session bus: the
// live VT frame, else the last lines of its output.
func paneViewScreen(pub *msg.NATSPublisher, pane string) ([]string, error) {
	rows, _, err := paneViewScreenVT(pub, pane)
	return rows, err
}

// paneViewScreenVT is paneViewScreen that also says which read answered:
// interactive is true when the rows are a running program's VT grid (raw, SGR
// codes kept), false when they are a shell pane's output.
func paneViewScreenVT(pub *msg.NATSPublisher, pane string) (rows []string, interactive bool, err error) {
	subject := msg.T("pane", pane, "snapshot")
	if res, err := pub.Request(subject, &msg.MsgGetPaneVT{}, paneViewScreenTimeout); err == nil {
		if vt, ok := res.(*msg.MsgPaneVTReply); ok && vt.Interactive && len(vt.Screen) > 0 {
			return vt.Screen, true, nil
		}
	}
	res, err := pub.Request(subject, &msg.MsgGetPaneSnapshot{NoHistories: true}, paneViewScreenTimeout)
	if err != nil {
		return nil, false, err
	}
	snap, ok := res.(*msg.MsgPaneSnapshotReply)
	if !ok {
		return nil, false, errors.New("pane views: unexpected snapshot reply")
	}
	return strings.Split(snap.Snapshot.Output, "\n"), false, nil
}

// startPaneViews brings B1 up: only with notify.needs_you.push: rysh, an
// upstream block and a server-minted daemon id, like the phone replies.
func (w *WorkspaceActor) startPaneViews() {
	if w.paneViews != nil || w.cfg.NotifyNeedsYou.Push != "rysh" || !w.cfg.Upstream.Enabled || w.pub == nil {
		return
	}
	up := w.cfg.Upstream
	ryshDir, session, fallback := w.cfg.RyshDir, w.currentSessionName(), w.ledgerDaemonID()
	pub := w.pub
	var known func() []string
	if w.agSetup != nil {
		known = w.agSetup.KnownSecrets
	}
	self, system := w.selfPID, w.actorSystem
	if self == nil || system == nil {
		return
	}
	go func() {
		id, minted := gateway.DaemonIDMinted(context.Background(), up, ryshDir, session, fallback)
		if !minted {
			slog.Info("pane views: no server-minted daemon id; phone views are off")
			return
		}
		conn, err := dialUpstream(up, "rysh-pane-views-"+session)
		if err != nil {
			slog.Info("pane views: no upstream connection; phone views are off", "err", err)
			return
		}
		waits := needsyou.DaemonWaits()
		v := &paneViewer{
			waitingNotify:   func(pane, id string) bool { return waits.Current(pane) == id },
			waitingApproval: teamapprove.ApprovalWaiting,
			screen:          func(pane string) ([]string, error) { return paneViewScreen(pub, pane) },
			redact: func(s string) string {
				var k []string
				if known != nil {
					k = known()
				}
				return tools.RedactSecrets(s, k)
			},
		}
		r, err := startPaneViewRunner(conn, up.WorkspaceName(), id, v)
		if err != nil {
			conn.Close()
			slog.Info("pane views: not started", "err", err)
			return
		}
		system.Root.Send(self, &paneViewsStartedMsg{runner: r, conn: conn})
	}()
}

func (w *WorkspaceActor) adoptPaneViews(m *paneViewsStartedMsg) {
	if w.paneViews != nil || w.shuttingDown {
		m.runner.Stop()
		m.conn.Close()
		return
	}
	w.paneViews, w.paneViewsConn = m.runner, m.conn
}

func (w *WorkspaceActor) stopPaneViews() {
	w.paneViews.Stop()
	if w.paneViewsConn != nil {
		w.paneViewsConn.Close()
	}
	w.paneViews, w.paneViewsConn = nil, nil
}
